/* Keep keepalive and write-timeout phase boundaries deterministic; include the real server. */
#include "pts.h"
#include <uv.h>

static uint64_t clock_now(void);
static size_t queued_now(const uv_stream_t *stream);
static int record_write(uv_write_t *req, uv_stream_t *stream, const uv_buf_t bufs[], unsigned count, uv_write_cb callback);
#define uv_hrtime clock_now
#define uv_stream_get_write_queue_size queued_now
#define uv_write record_write
#include "../../../runtime/src/http.c"
#undef uv_hrtime
#undef uv_stream_get_write_queue_size
#undef uv_write

static uint64_t now = UINT64_C(1000000000);
static unsigned clock_reads;
static size_t queued_bytes;

static uint64_t clock_now(void) {
  clock_reads++;
  return now;
}

static size_t queued_now(const uv_stream_t *stream) {
  (void)stream;
  return queued_bytes;
}

static int record_write(uv_write_t *req, uv_stream_t *stream, const uv_buf_t bufs[], unsigned count, uv_write_cb callback) {
  (void)stream;
  (void)bufs;
  (void)count;
  (void)callback;
  (void)req;
  return 0;
}

static void require(bool condition, const char *message) {
  if (!condition) {
    fprintf(stderr, "idle timer assertion: %s\n", message);
    exit(1);
  }
}

static connection *bare_connection(listener *l) {
  connection *c = checked(calloc(1, sizeof *c));
  require(uv_tcp_init(pts_uv_loop(), &c->tcp) == 0, "TCP init");
  c->listener = l;
  c->roots = checked(GC_MALLOC_UNCOLLECTABLE(sizeof *c->roots));
  c->roots->request = PTS_VALUE_ABSENT;
  add_to_table(c);
  l->connections = c;
  return c;
}

static void finish_write(connection *c, int status) {
  write_request *w = checked(calloc(1, sizeof *w));
  w->connection = c;
  w->bytes = checked(malloc(1));
  on_written(&w->req, status);
}

static connection *expect_continue(listener *l) {
  const char *input = "POST / HTTP/1.1\r\nHost: loopback\r\nContent-Length: 2\r\nExpect: 100-continue\r\n\r\na";
  connection *c = bare_connection(l);
  c->headers_pending = true;
  c->in_len = strlen(input);
  c->in_cap = c->in_len + 1;
  c->in = checked(malloc(c->in_cap));
  memcpy(c->in, input, c->in_cap);
  return c;
}

int main(int argc, char **argv) {
  require(argc == 2, "select keepalive, write-absolute, write-zero, write-holds, write-drain, continue, stop-disarm, or first-byte");
  setenv("PTS_THREADS", "1", 1);
  pts_runtime_init(argc, argv);
  server s = {0};
  listener l = {.server = &s};
  connection *c = NULL;
  if (strcmp(argv[1], "keepalive") == 0) {
    s.keep_alive_timeout = 500;
    c = bare_connection(&l);
    c->arm_keepalive = true;
    finish_write(c, 0);
    require(c->deadline_phase == DEADLINE_KEEPALIVE, "drained keep-alive did not arm the idle clock");
    require(c->deadline_at == now + UINT64_C(500000000), "idle budget is not keepAliveTimeout");
    uint64_t at = c->deadline_at;
    uv_timer_stop(c->deadline);
    on_deadline(c->deadline);
    require(!c->closing && c->deadline_at == at && c->deadline_phase == DEADLINE_KEEPALIVE, "early idle callback closed");
    now = at;
    uv_timer_stop(c->deadline);
    on_deadline(c->deadline);
    require(c->closing, "keepAliveTimeout did not close an idle connection");
  } else if (strcmp(argv[1], "write-absolute") == 0) {
    s.write_timeout = 400;
    c = bare_connection(&l);
    queued_bytes = 1000;
    arm_write_timeout(c);
    uint64_t at = c->deadline_at;
    require(c->deadline_phase == DEADLINE_WRITE && at == now + UINT64_C(400000000), "write budget was not armed");
    now += UINT64_C(100000000);
    queued_bytes = 400;
    arm_write_timeout(c);
    require(c->deadline_at == at && c->deadline_phase == DEADLINE_WRITE, "partial progress refreshed writeTimeout");
    now = at;
    uv_timer_stop(c->deadline);
    on_deadline(c->deadline);
    require(c->closing, "writeTimeout did not close an unread response");
  } else if (strcmp(argv[1], "write-holds") == 0) {
    /* A complete follower head would replace the write budget at header completion. */
    const char *input = "POST /next HTTP/1.1\r\nHost: loopback\r\nContent-Length: 5\r\n\r\n";
    s.write_timeout = 400;
    s.headers_timeout = 50;
    s.request_timeout = 50;
    c = bare_connection(&l);
    c->headers_pending = true;
    c->in_len = strlen(input);
    c->in_cap = c->in_len + 1;
    c->in = checked(malloc(c->in_cap));
    memcpy(c->in, input, c->in_cap);
    queued_bytes = 1000;
    arm_write_timeout(c);
    uint64_t at = c->deadline_at;
    process(c);
    require(c->deadline_phase == DEADLINE_WRITE && c->deadline_at == at, "a pipelined follower replaced writeTimeout");
    require(c->headers_pending && !c->continued && !c->busy && !c->closing, "writeTimeout parsed a follower");
  } else if (strcmp(argv[1], "write-drain") == 0) {
    s.write_timeout = 400;
    s.keep_alive_timeout = 500;
    c = bare_connection(&l);
    queued_bytes = 1000;
    pts_http_unacked_stand_in = 1000; /* libuv can copy the buffer before the peer acknowledges it */
    arm_write_timeout(c);
    uint64_t at = c->deadline_at;
    require(c->deadline_phase == DEADLINE_WRITE, "write budget missing before the drain");
    queued_bytes = 0;
    c->arm_keepalive = true;
    finish_write(c, 0);
    require(c->deadline_phase == DEADLINE_WRITE && c->deadline_at == at && !c->closing,
            "kernel-held bytes released writeTimeout");
    uv_timer_stop(c->deadline);
    on_deadline(c->deadline);
    require(c->deadline_phase == DEADLINE_WRITE && c->deadline_at == at && !c->closing,
            "an early poll closed or moved a held write");
    pts_http_unacked_stand_in = 0;
    uv_timer_stop(c->deadline);
    on_deadline(c->deadline);
    require(c->deadline_phase == DEADLINE_KEEPALIVE && !c->closing, "acknowledged bytes did not start keepalive");
    require(c->deadline_at == now + UINT64_C(500000000), "keepalive did not start when the write was taken");
  } else if (strcmp(argv[1], "write-zero") == 0) {
    s.write_timeout = 0;
    s.keep_alive_timeout = 0;
    c = bare_connection(&l);
    queued_bytes = 1000;
    arm_write_timeout(c);
    require(c->deadline_phase == DEADLINE_NONE && c->deadline_at == 0, "writeTimeout 0 armed a timer");
    c->arm_keepalive = true;
    queued_bytes = 0;
    finish_write(c, 0);
    require(c->deadline_phase == DEADLINE_NONE && c->deadline_at == 0 && !c->closing, "keepAliveTimeout 0 armed a timer or closed");
  } else if (strcmp(argv[1], "continue") == 0) {
    s.write_timeout = 50;
    s.keep_alive_timeout = 50;
    s.request_timeout = 1000;
    c = expect_continue(&l);
    process(c);
    require(c->continued, "100 Continue was not sent");
    require(c->deadline_phase == DEADLINE_REQUEST, "100 Continue armed writeTimeout");
    require(c->deadline_at == c->request_deadline_at && c->deadline_at == UINT64_C(2000000000),
            "100 Continue replaced the request budget");
  } else if (strcmp(argv[1], "stop-disarm") == 0) {
    s.write_timeout = 100;
    c = bare_connection(&l);
    queued_bytes = 500;
    arm_write_timeout(c);
    c->arm_keepalive = true;
    require(c->deadline_phase == DEADLINE_WRITE, "write budget missing before stop");
    atomic_store(&s.stopped, true);
    stop_listening(&l);
    require(!c->closing && c->close_when_drained, "stop() dropped a queued answer");
    require(c->deadline_phase == DEADLINE_NONE && c->deadline_at == 0 && !c->arm_keepalive,
            "stop() left writeTimeout or keepalive armed");
    on_deadline(c->deadline); /* the timer is still allocated; a late callback must not close */
    require(!c->closing && c->close_when_drained, "a callback after stop() closed a queued answer");
  } else if (strcmp(argv[1], "first-byte") == 0) {
    s.keep_alive_timeout = 5000;
    s.headers_timeout = 600;
    s.request_timeout = 1000;
    c = bare_connection(&l);
    c->deadline_phase = DEADLINE_KEEPALIVE;
    c->deadline_at = now + UINT64_C(5000000000);
    c->headers_pending = true;
    c->in_len = 1;
    c->in_cap = 2;
    c->in = checked(malloc(c->in_cap));
    c->in[0] = 'G';
    process(c);
    require(!c->closing && c->deadline_phase == DEADLINE_REQUEST, "the first byte left keepalive armed");
    require(c->deadline_at == now + UINT64_C(600000000) && c->request_deadline_at == now + UINT64_C(1000000000),
            "the first byte did not start the request budgets");
    c->deadline_phase = DEADLINE_NONE;
    stop_deadline(c);
    start_keepalive_if_idle(c);
    require(c->deadline_phase == DEADLINE_NONE && c->deadline_at == 0, "buffered input armed keepalive");
  } else {
    require(false, "unknown mode");
  }
  if (c != NULL && !c->closing) {
    close_connection(c);
  }
  uv_run(pts_uv_loop(), UV_RUN_NOWAIT);
  puts("idle deadline phase controls passed");
  return 0;
}
