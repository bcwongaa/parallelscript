#include "pts.h"

#include <errno.h>
#include <gc_gcj.h>
#include <pthread.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/resource.h>

/* The collector runs once the program has allocated as much as the heap holds (D-060), as
 * Go's default GOGC=100 does; bdwgc's own default (3) collects three times as often. The
 * GC_FREE_SPACE_DIVISOR environment variable still overrides it. */
enum { FREE_SPACE_DIVISOR = 1 };

/* The heap starts at 4 MiB, as Go's minimum heap target does, so that a program that keeps
 * little alive isn't collected every few hundred KiB (D-112). GC_INITIAL_HEAP_SIZE overrides it. */
enum { INITIAL_HEAP_SIZE = 4 << 20 };

/* Marking runs on this many threads (D-131): bdwgc's default, one per core, made threads
 * that allocate heavily slower on every count we measured, and one was slower than two
 * for one thread. The GC_MARKERS environment variable still overrides it. */
enum { GC_MARKER_THREADS = 2 };

#if defined(__has_feature)
#if __has_feature(address_sanitizer)
/*
 * What AddressSanitizer starts with in the sanitize profile, which ASAN_OPTIONS overrides.
 * The loops and bdwgc's heap live as long as the process, which LeakSanitizer takes for
 * leaks, and bdwgc can't see the fake frames ASan keeps locals in to detect their use after
 * return, so it would free what only they refer to.
 */
const char *__asan_default_options(void);
__attribute__((used, visibility("default"), no_sanitize("address", "undefined"))) const char *__asan_default_options(void) {
  return "detect_leaks=0:detect_stack_use_after_return=0";
}
#endif
#endif

/*
 * Raises the limit of open files to the most the system allows, as Node does at its start
 * (PlatformInit): macOS's default is 256, which a server or a program fetching in parallel
 * soon reaches. A hard limit of RLIM_INFINITY isn't what setrlimit takes on macOS, so the
 * most it takes up to 2^20 is searched for.
 */
static void raise_open_files_limit(void) {
  struct rlimit limit;
  if (getrlimit(RLIMIT_NOFILE, &limit) != 0 || limit.rlim_cur == limit.rlim_max) {
    return;
  }
  rlim_t low = limit.rlim_cur, high = (rlim_t)1 << 20;
  if (limit.rlim_max != RLIM_INFINITY) {
    low = high = limit.rlim_max;
  }
  do {
    limit.rlim_cur = low + (high - low) / 2;
    if (setrlimit(RLIMIT_NOFILE, &limit) != 0) {
      high = limit.rlim_cur;
    } else {
      low = limit.rlim_cur;
    }
  } while (low + 1 < high);
}

void pts_runtime_init(int argc, char **argv) {
  signal(SIGPIPE, SIG_IGN);
  raise_open_files_limit();
  pts_process_init(argc, argv);
  GC_set_markers_count(GC_MARKER_THREADS);
  GC_INIT();
  if (getenv("GC_FREE_SPACE_DIVISOR") == NULL) {
    GC_set_free_space_divisor(FREE_SPACE_DIVISOR);
  }
  if (getenv("GC_INITIAL_HEAP_SIZE") == NULL) {
    GC_expand_hp(INITIAL_HEAP_SIZE);
  }
  GC_allow_register_threads();
  GC_init_gcj_malloc(GC_GCJ_RESERVED_MARK_PROC_INDEX, NULL); /* objects: see pts_object_new */
  pts_time_origin_init();
  pts_stack_limit_init();
}

void pts_check_output(void *stream) {
  if (errno == EPIPE && ferror(stream)) {
    signal(SIGPIPE, SIG_DFL);
    raise(SIGPIPE);
  }
}

void pts_flush_output(void *stream) {
  errno = 0;
  fflush(stream);
  pts_check_output(stream);
}

_Thread_local uintptr_t pts_stack_limit;

/* What the guard leaves of the stack for throwing RangeError: formatting it, allocating (and perhaps collecting) and capturing frames. */
enum { STACK_RESERVE = 256 * 1024 };

#if defined(__APPLE__)
void pts_stack_limit_init(void) {
  pthread_t self = pthread_self();
  size_t size = pthread_get_stacksize_np(self);
  if (size > 2 * STACK_RESERVE) {
    pts_stack_limit = (uintptr_t)pthread_get_stackaddr_np(self) - size + STACK_RESERVE; /* the address is the stack's top */
  }
}
#else
void pts_stack_limit_init(void) {
  pthread_attr_t attributes;
  if (pthread_getattr_np(pthread_self(), &attributes) != 0) {
    return; /* no limit: deep recursion crashes as before */
  }
  void *low;
  size_t size;
  if (pthread_attr_getstack(&attributes, &low, &size) == 0 && size > 2 * STACK_RESERVE) {
    pts_stack_limit = (uintptr_t)low + STACK_RESERVE;
  }
  pthread_attr_destroy(&attributes);
}
#endif

void pts_throw_stack_overflow(void) { pts_throw_new(&pts_type_builtin_RangeError, "Maximum call stack size exceeded"); }

#if defined(__x86_64__)
/*
 * Where pts_stack_check jumps, from anywhere in a function: before or after its prologue,
 * so the stack's alignment is unknown. It has no unwind information, so a stack trace
 * taken from here stops at it.
 */
__asm__(".text\n"
        ".globl pts_stack_overflow_stub\n"
        ".type pts_stack_overflow_stub, @function\n"
        "pts_stack_overflow_stub:\n"
        "  andq $-16, %rsp\n"
        "  call pts_throw_stack_overflow\n"
        "  ud2\n"
        ".size pts_stack_overflow_stub, .-pts_stack_overflow_stub\n");
#endif

/* Recursive, so that a thread that fails while it reports an error still ends the process. */
#if defined(__APPLE__)
static pthread_mutex_t exit_lock = PTHREAD_RECURSIVE_MUTEX_INITIALIZER;
#else
static pthread_mutex_t exit_lock = PTHREAD_RECURSIVE_MUTEX_INITIALIZER_NP;
#endif

void pts_begin_exit(void) { pthread_mutex_lock(&exit_lock); }

void pts_panic(const char *error_name, const char *format, ...) {
  pts_begin_exit();
  pts_flush_output(stdout);
  fprintf(stderr, "Uncaught %s: ", error_name);
  va_list args;
  va_start(args, format);
  vfprintf(stderr, format, args);
  va_end(args);
  fputc('\n', stderr);
  exit(1);
}

void pts_unreachable(void) { pts_panic("Error", "internal compiler error: a function ended without returning its value"); }

void pts_throw_uninitialized(const char *name) {
  pts_throw_new(&pts_type_builtin_ReferenceError, "Cannot access '%s' before initialization", name);
}

void pts_throw_unset_field(const char *field, const char *member) {
  if (member != NULL) {
    pts_throw_new(&pts_type_builtin_TypeError, "Cannot read properties of undefined (reading '%s')", member);
  }
  pts_throw_new(&pts_type_builtin_TypeError, "The field '%s' is undefined: it is read before the constructor sets it", field);
}
