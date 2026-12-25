#include "pts.h"

#include "scheduler_internal.h"

#include <stdatomic.h>
#include <stdlib.h>
#include <uv.h>

/*
 * The event loop's timers (D-114, D-245) on the thread's libuv loop (scheduler.c, D-121),
 * as Node's. setTimeout and setInterval timers of one duration wait in a list, in the
 * order they were set, and the lists wait in a heap ordered by when each is due, then by
 * when it was made or last put back, behind one uv timer armed for the first. So a timer
 * may run before one that was due earlier, when its duration's list comes first; Node's
 * lib/internal/timers.js orders them this way. setImmediate's callbacks wait in a queue
 * that a uv check handle runs after the loop polls. Microtasks run after each callback,
 * as in Node.
 *
 * A timer or immediate belongs to the loop that made it, and only that loop touches its
 * lists, heap, queue and counts (D-139). Other threads (other loops, pool threads) may
 * still clear, ref, unref and refresh it: clearing takes effect at once through the atomic
 * phase, so the callback doesn't start after clearTimeout returns, and the rest runs on
 * the owning loop by a message (pts_post_call).
 */

typedef struct timer_list timer_list;

/* Where a timer is in its life; any thread may clear it, its loop does the rest. */
enum timer_phase {
  TIMER_CLEARED, /* for good: refresh doesn't set it again */
  TIMER_ACTIVE,  /* in a list, or running */
  TIMER_FIRED,   /* a setTimeout whose callback has run; refresh sets it again (C135) */
};

struct pts_timer {
  const pts_type *type;
  pts_value callback;
  pts_array *args;            /* the arguments to call it with, or NULL */
  uint64_t delay;             /* in ms, at least 1 */
  uint64_t start;             /* the loop's ms it counts its delay from */
  timer_list *list;           /* the list it waits in, or NULL */
  pts_timer *previous, *next; /* in that list */
  uint16_t loop;              /* the loop it belongs to */
  bool repeat;                /* setInterval's */
  bool counted;               /* counted in its loop's referenced timers while in a list */
  _Atomic(enum timer_phase) phase;
  atomic_bool referenced;     /* keeps the loop alive (ref, unref): what the program asked, which the loop applies */
};

/* The waiting timers of one duration, in the order they were set (Node's TimersList). */
struct timer_list {
  uint64_t delay;
  uint64_t due;   /* no later than its first timer is, in the loop's ms */
  uint64_t order; /* when it was made or put back, among lists due at the same time */
  size_t slot;    /* its index in the heap */
  pts_timer *first, *last;
  timer_list *chain; /* the next list in its bucket */
};

const pts_type pts_type_builtin_Timeout = {
    .kind = PTS_KIND_OBJECT,
    .gc_descr = PTS_GC_NO_POINTERS, /* allocated with GC_MALLOC and scanned whole */
    .name = "Timeout",
    .size = sizeof(pts_timer),
};

typedef struct immediate {
  const pts_type *type;
  struct immediate *next;
  pts_value callback;
  pts_array *args;
  atomic_bool active; /* not run or cleared yet; any thread may clear it */
} immediate;

static const pts_type immediate_type = {
    .kind = PTS_KIND_OBJECT,
    .gc_descr = PTS_GC_NO_POINTERS,
    .name = "Immediate",
    .size = sizeof(immediate),
};

/* A thread's timers: libuv's handles (malloc'd, holding no collected pointers) and ours (uncollectable, so the collector scans the heap and queue it holds). */
typedef struct loop_state {
  uv_loop_t *loop;
  uv_timer_t *timer;
  uv_check_t *check;
  uv_idle_t *idle; /* keeps the loop from blocking in poll while immediates wait */
  timer_list **heap; /* every list, the first due first */
  timer_list **buckets; /* every list by its duration: as many buckets as the heap has room for lists, a power of two */
  size_t count, capacity;
  uint64_t order;
  uint64_t earliest; /* on_timer runs no sooner than this, in the loop's ms */
  bool running;      /* on_timer is running callbacks */
  size_t referenced; /* active timers that keep the loop alive */
  immediate *first, *last;
} loop_state;

static _Thread_local loop_state *state;

static void *checked(void *memory) {
  if (memory == NULL) {
    pts_panic("RangeError", "Out of memory in the event loop");
  }
  return memory;
}

static void on_timer(uv_timer_t *handle);
static void on_check(uv_check_t *handle);

void pts_loop_init(void) {
  if (state != NULL) {
    return;
  }
  uv_loop_t *loop = pts_uv_loop(); /* first: it throws on a thread without a loop, which would leak the state */
  loop_state *s = checked(GC_MALLOC_UNCOLLECTABLE(sizeof *s));
  s->loop = loop;
  s->timer = checked(malloc(sizeof *s->timer));
  s->check = checked(malloc(sizeof *s->check));
  s->idle = checked(malloc(sizeof *s->idle));
  uv_timer_init(s->loop, s->timer);
  uv_check_init(s->loop, s->check);
  uv_idle_init(s->loop, s->idle);
  s->timer->data = s->check->data = s;
  state = s;
}

/* ---------------------------------------------------------------- lists of timers, and the heap of lists */

static bool earlier(const timer_list *a, const timer_list *b) { return a->due < b->due || (a->due == b->due && a->order < b->order); }

static void place(loop_state *s, size_t slot, timer_list *list) {
  s->heap[slot] = list;
  list->slot = slot;
}

static void sift_up(loop_state *s, size_t slot) {
  timer_list *list = s->heap[slot];
  while (slot > 0 && earlier(list, s->heap[(slot - 1) / 2])) {
    place(s, slot, s->heap[(slot - 1) / 2]);
    slot = (slot - 1) / 2;
  }
  place(s, slot, list);
}

static void sift_down(loop_state *s, size_t slot) {
  timer_list *list = s->heap[slot];
  for (;;) {
    size_t child = 2 * slot + 1;
    if (child >= s->count) {
      break;
    }
    if (child + 1 < s->count && earlier(s->heap[child + 1], s->heap[child])) {
      child++;
    }
    if (!earlier(s->heap[child], list)) {
      break;
    }
    place(s, slot, s->heap[child]);
    slot = child;
  }
  place(s, slot, list);
}

/* The bucket of a duration's list; capacity is a power of two. Fibonacci hashing, so that durations with a common factor spread. */
static timer_list **bucket_of(timer_list **buckets, size_t capacity, uint64_t delay) {
  return &buckets[(delay * UINT64_C(0x9E3779B97F4A7C15) >> 32) & (capacity - 1)];
}

static timer_list *find_list(const loop_state *s, uint64_t delay) {
  timer_list *list = s->capacity == 0 ? NULL : *bucket_of(s->buckets, s->capacity, delay);
  while (list != NULL && list->delay != delay) {
    list = list->chain;
  }
  return list;
}

/* Makes room for one more list in the heap and the buckets. */
static void reserve_list(loop_state *s) {
  if (s->count < s->capacity) {
    return;
  }
  size_t capacity = s->capacity ? 2 * s->capacity : 16;
  timer_list **heap = checked(GC_MALLOC(capacity * sizeof *heap));
  timer_list **buckets = checked(GC_MALLOC(capacity * sizeof *buckets));
  for (size_t i = 0; i < s->count; i++) {
    timer_list **bucket = bucket_of(buckets, capacity, s->heap[i]->delay);
    heap[i] = s->heap[i];
    heap[i]->chain = *bucket;
    *bucket = heap[i];
  }
  pts_publish();
  s->heap = heap;
  s->buckets = buckets;
  s->capacity = capacity;
}

/* A new empty list for a duration that has none. */
static timer_list *add_list(loop_state *s, uint64_t delay, uint64_t due) {
  reserve_list(s);
  timer_list *list = checked(GC_MALLOC(sizeof *list));
  timer_list **bucket = bucket_of(s->buckets, s->capacity, delay);
  list->delay = delay;
  list->due = due;
  list->order = s->order++;
  list->chain = *bucket;
  pts_publish(); /* the list, before the heap and its bucket hold it (D-226) */
  *bucket = list;
  place(s, s->count++, list);
  sift_up(s, list->slot);
  return list;
}

static void remove_list(loop_state *s, timer_list *list) {
  timer_list **link = bucket_of(s->buckets, s->capacity, list->delay);
  while (*link != list) {
    link = &(*link)->chain;
  }
  *link = list->chain;
  size_t slot = list->slot;
  timer_list *last = s->heap[--s->count];
  s->heap[s->count] = NULL;
  if (slot < s->count) {
    place(s, slot, last);
    sift_up(s, slot);
    sift_down(s, last->slot);
  }
}

/* The loop's time read afresh, as Node's getLibuvNow reads it: the time cached at the loop's last turn is stale after synchronous work or a sleep. */
static uint64_t now_of(loop_state *s) {
  uv_update_time(s->loop);
  return uv_now(s->loop);
}

/* Arms the uv timer for the first list due, and keeps the loop alive while a referenced timer waits. libuv waits from the time it last read, so the time is read afresh: callbacks may have run since. What timer callbacks do to the timers is armed for once, when they have all run (on_timer): reading the time at each set, clear or unref would push `earliest` past timers that are already due. */
static void arm(loop_state *s) {
  if (s->running) {
    return; /* on_timer arms once its timers have run */
  }
  if (s->count == 0) {
    uv_timer_stop(s->timer);
    return;
  }
  uint64_t now = now_of(s);
  uint64_t due = s->heap[0]->due > s->earliest ? s->heap[0]->due : s->earliest;
  uv_timer_start(s->timer, on_timer, due > now ? due - now : 0, 0);
  if (s->referenced > 0) {
    uv_ref((uv_handle_t *)s->timer);
  } else {
    uv_unref((uv_handle_t *)s->timer);
  }
}

/* Takes a timer out of its list, and out of the loop's count of referenced timers; the list stays, also when it is empty. */
static void unlink_timer(loop_state *s, pts_timer *timer) {
  timer_list *list = timer->list;
  *(timer->previous == NULL ? &list->first : &timer->previous->next) = timer->next;
  *(timer->next == NULL ? &list->last : &timer->next->previous) = timer->previous;
  timer->list = NULL;
  timer->previous = timer->next = NULL;
  s->referenced -= timer->counted;
}

/* Puts a timer at the end of its duration's list, due its delay after start (the loop's time when it was scheduled, now_of). A list keeps the due time of the timer it was made for. */
static void schedule(loop_state *s, pts_timer *timer, uint64_t start) {
  if (timer->list != NULL) {
    unlink_timer(s, timer);
  }
  timer_list *list = find_list(s, timer->delay);
  if (list == NULL) {
    list = add_list(s, timer->delay, start + timer->delay);
  }
  timer->start = start;
  timer->counted = atomic_load(&timer->referenced);
  s->referenced += timer->counted;
  timer->list = list;
  timer->previous = list->last;
  pts_publish(); /* the timer, before its list holds it (D-226) */
  *(list->last == NULL ? &list->first : &list->last->next) = timer;
  list->last = timer;
}

/* Runs a callback with its arguments; then the microtasks it queued run, as after every callback in Node. */
static void run_callback(pts_value callback, pts_array *args) {
  PTS_STATIC_STRING(text, PTS_STRING_ASCII, 8, 8, "callback");
  size_t argc = args == NULL ? 0 : pts_array_length_of(args);
  pts_value argv[argc > 0 ? argc : 1];
  for (size_t i = 0; i < argc; i++) {
    argv[i] = pts_array_element(args, (double)i);
  }
  pts_dynamic_call(callback, text, (uint32_t)argc, argv);
}

/* Node's listOnTimeout: the timers of a list that is due, in order, each followed by its microtasks. At the first that isn't due by now the list goes back in the heap for it. An interval is due again its delay after its callback started (Node's getLibuvNow before it). */
static void run_list(loop_state *s, timer_list *list, uint64_t now) {
  pts_timer *timer;
  bool ran = false;
  while ((timer = list->first) != NULL) {
    uint64_t due = timer->start + timer->delay;
    if (due > now) {
      list->due = due;
      list->order = s->order++;
      sift_down(s, list->slot);
      return;
    }
    if (ran) {
      pts_run_microtasks();
    }
    ran = true;
    if (timer->list != NULL) {
      unlink_timer(s, timer);
    }
    if (atomic_load(&timer->phase) != TIMER_ACTIVE) {
      continue; /* cleared by another thread, whose message hasn't come yet */
    }
    uint64_t started = timer->repeat ? now_of(s) : now;
    run_callback(timer->callback, timer->args);
    if (timer->repeat && atomic_load(&timer->phase) == TIMER_ACTIVE) {
      schedule(s, timer, started);
    } else if (timer->list == NULL) { /* not refreshed by its callback */
      enum timer_phase running = TIMER_ACTIVE;
      atomic_compare_exchange_strong(&timer->phase, &running, TIMER_FIRED);
    }
  }
  if (find_list(s, list->delay) == list) { /* a callback may have cleared its last timer, and the list with it */
    remove_list(s, list);
  }
}

/* Node's processTimers: every list due by now, in order. The next one runs no sooner than 1 ms after libuv last read the time, as in Node's RunTimers: that was before the last callback, unless the callback set a timer. */
static void on_timer(uv_timer_t *handle) {
  loop_state *s = handle->data;
  uint64_t now = now_of(s);
  bool ran = false;
  s->running = true;
  while (s->count > 0 && s->heap[0]->due <= now) {
    timer_list *list = s->heap[0];
    if (ran) {
      pts_run_microtasks();
    }
    ran = true;
    run_list(s, list, now);
  }
  s->earliest = uv_now(s->loop) + 1;
  pts_run_microtasks();
  s->running = false;
  arm(s);
}

/* The delay setTimeout takes: at least 1 ms, and 1 for anything that isn't a number of ms up to 2^31 - 1, as Node's. */
static uint64_t delay_of(pts_value ms) {
  double delay = ms == PTS_VALUE_UNDEFINED ? 1 : pts_value_to_number(ms);
  if (!(delay >= 1 && delay <= 2147483647.0)) {
    return 1;
  }
  return (uint64_t)delay;
}

pts_value pts_timer_set(pts_value callback, pts_value ms, pts_array *args, bool repeat) {
  if (!pts_value_is_object(callback) || pts_value_as_object(callback)->type->kind != PTS_KIND_FUNCTION) {
    pts_string *shown = pts_value_to_string(callback);
    pts_throw_new(&pts_type_builtin_TypeError, "The \"callback\" argument must be of type function. Received %.*s", (int)shown->byte_len, shown->bytes);
  }
  pts_loop_init();
  pts_timer *timer = checked(GC_MALLOC(sizeof *timer));
  timer->type = &pts_type_builtin_Timeout;
  timer->callback = callback;
  timer->args = args != NULL && pts_array_length_of(args) > 0 ? args : NULL;
  timer->delay = delay_of(ms);
  timer->repeat = repeat;
  timer->loop = pts_own_loop(); /* whose heap it is in, also when this thread helps another loop's operation */
  atomic_init(&timer->phase, TIMER_ACTIVE);
  atomic_init(&timer->referenced, true);
  schedule(state, timer, now_of(state));
  arm(state);
  pts_publish();
  return pts_value_from_object(timer);
}

static pts_timer *as_timer(pts_value value) {
  if (!pts_value_is_object(value) || pts_value_as_object(value)->type != &pts_type_builtin_Timeout) {
    return NULL;
  }
  return (pts_timer *)pts_value_as_object(value);
}

/* Runs an operation on a timer's loop: now if this thread is that loop, else by a message to it. */
static void on_owner(pts_timer *timer, void (*operation)(void *timer)) {
  if (timer->loop == pts_current_loop) {
    operation(timer);
  } else {
    pts_post_call(timer->loop, operation, timer);
  }
}

/* On the timer's loop: a cleared timer leaves its list. The list goes with a referenced timer that was its last, and stays until it is due after an unreferenced one, which Node's internals set and clear often: the next timer of that duration then takes the list's place in the order. */
static void remove_cleared(void *data) {
  pts_timer *timer = data;
  timer_list *list = timer->list;
  if (list != NULL) {
    unlink_timer(state, timer);
  } else {
    list = find_list(state, timer->delay); /* a running timer that clears itself */
  }
  if (list != NULL) {
    if (atomic_load(&timer->referenced) && list->first == NULL) {
      remove_list(state, list);
    }
    arm(state);
  }
}

void pts_timer_clear(pts_value value) {
  pts_timer *timer = as_timer(value);
  if (timer != NULL && atomic_exchange(&timer->phase, TIMER_CLEARED) == TIMER_ACTIVE) { /* clearTimeout of undefined, of another value, or of a timer that has fired: nothing to remove */
    on_owner(timer, remove_cleared);
  }
}

/* On the timer's loop: its count of referenced timers follows what the program asked of the timer. */
static void apply_ref(void *data) {
  pts_timer *timer = data;
  bool referenced = atomic_load(&timer->referenced);
  if (timer->list != NULL && timer->counted != referenced) {
    timer->counted = referenced;
    state->referenced += referenced ? 1 : (size_t)-1;
    arm(state);
  }
}

pts_value pts_timer_ref(pts_value value, bool referenced) {
  pts_timer *timer = as_timer(value);
  if (timer != NULL && atomic_exchange(&timer->referenced, referenced) != referenced) {
    on_owner(timer, apply_ref);
  }
  return value;
}

bool pts_timer_has_ref(pts_value value) {
  pts_timer *timer = as_timer(value);
  return timer != NULL && atomic_load(&timer->referenced);
}

/* On the timer's loop: a timer that isn't cleared is due its delay from now, also one that has fired (C135). An interval's callback schedules it once more when it returns, from when it started. */
static void reschedule(void *data) {
  pts_timer *timer = data;
  enum timer_phase fired = TIMER_FIRED;
  if (atomic_compare_exchange_strong(&timer->phase, &fired, TIMER_ACTIVE) || fired == TIMER_ACTIVE) {
    schedule(state, timer, now_of(state));
    arm(state);
  }
}

pts_value pts_timer_refresh(pts_value value) {
  pts_timer *timer = as_timer(value);
  if (timer != NULL) {
    on_owner(timer, reschedule);
  }
  return value;
}

/* ---------------------------------------------------------------- a loop that sleeps (scheduler.c) */

int64_t pts_loop_timer_wait(void) {
  if (state == NULL || state->count == 0) {
    return -1;
  }
  uint64_t now = now_of(state);
  uint64_t due = state->heap[0]->due;
  return due > now ? (int64_t)(due - now) : 0;
}

void pts_loop_run_due_timers(void) {
  if (state != NULL && state->count > 0) {
    uv_update_time(state->loop);
    on_timer(state->timer);
  }
}

/* ---------------------------------------------------------------- immediates */

/* Node's processImmediate: the immediates queued before this round, each followed by its microtasks. */
static void on_check(uv_check_t *handle) {
  loop_state *s = handle->data;
  immediate *last = s->last;
  while (s->first != NULL) {
    immediate *next = s->first;
    s->first = next->next;
    if (s->first == NULL) {
      s->last = NULL;
    }
    if (atomic_exchange(&next->active, false)) {
      run_callback(next->callback, next->args);
      pts_run_microtasks();
    }
    if (next == last) {
      break;
    }
  }
  if (s->first == NULL) {
    uv_check_stop(s->check);
    uv_idle_stop(s->idle);
  }
}

static void on_idle(uv_idle_t *handle) { (void)handle; }

pts_value pts_immediate_set(pts_value callback, pts_array *args) {
  if (!pts_value_is_object(callback) || pts_value_as_object(callback)->type->kind != PTS_KIND_FUNCTION) {
    pts_string *shown = pts_value_to_string(callback);
    pts_throw_new(&pts_type_builtin_TypeError, "The \"callback\" argument must be of type function. Received %.*s", (int)shown->byte_len, shown->bytes);
  }
  pts_loop_init();
  immediate *it = checked(GC_MALLOC(sizeof *it));
  it->type = &immediate_type;
  it->callback = callback;
  it->args = args != NULL && pts_array_length_of(args) > 0 ? args : NULL;
  atomic_init(&it->active, true);
  pts_publish();
  if (state->last != NULL) {
    state->last->next = it;
  } else {
    state->first = it;
    uv_check_start(state->check, on_check);
    uv_idle_start(state->idle, on_idle);
  }
  state->last = it;
  return pts_value_from_object(it);
}

/* From any thread: the queue is its loop's, and on_check skips a cleared immediate. */
void pts_immediate_clear(pts_value value) {
  if (pts_value_is_object(value) && pts_value_as_object(value)->type == &immediate_type) {
    atomic_store(&((immediate *)pts_value_as_object(value))->active, false);
  }
}

/* ---------------------------------------------------------------- performance.now() */

static uint64_t time_origin;

void pts_time_origin_init(void) { time_origin = uv_hrtime(); }

double pts_performance_now(void) { return (double)(uv_hrtime() - time_origin) / 1e6; }
