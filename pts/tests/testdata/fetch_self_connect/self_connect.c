/*
 * Regression test for TCP simultaneous-open self-connect handling in pts/runtime/src/fetch.c.
 *
 * Compiles fetch.c directly with lightweight hooks on uv_getaddrinfo, uv_freeaddrinfo,
 * uv_tcp_connect, and uv_close so we can deterministically transfer a pre-bound loopback
 * socket (via uv_tcp_open) directly into uv_tcp_connect targeting its own bound address,
 * eliminating any TOCTOU port race while forcing a real kernel TCP self-connect (local == peer).
 *
 * Verifies:
 *   - https-ipv6-fallback / https-ipv4-fallback: self-connect on address 1 is treated as
 *     ECONNREFUSED (never sending ClientHello to itself / mbedTLS -0x7700) and falls back to
 *     the real HTTPS server on address 2 (HTTP 200).
 *   - http-ipv6-fallback / http-ipv4-fallback: same fallback for plain HTTP (HTTP 200).
 *   - sole-ipv4-https / sole-ipv4-http / sole-ipv6-https: self-connect on the only address
 *     fails cleanly with connect ECONNREFUSED instead of a protocol/TLS error.
 *   - normal-https / normal-http: ordinary connections are not misclassified as self-connects.
 *   - abort-during-retry: aborting while the self-connected socket is closing for retry frees
 *     the client cleanly with no leaks or use-after-free under ASan/UBSan.
 */
#include "pts.h"

#include "http_internal.h"
#include "scheduler_internal.h"
#include "tls_internal.h"

#include <arpa/inet.h>
#include <netdb.h>
#include <netinet/in.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <unistd.h>
#include <uv.h>

static int probe_uv_getaddrinfo(uv_loop_t *loop, uv_getaddrinfo_t *req, uv_getaddrinfo_cb cb, const char *node, const char *service,
                                const struct addrinfo *hints);
static void probe_uv_freeaddrinfo(struct addrinfo *ai);
static int probe_uv_tcp_connect(uv_connect_t *req, uv_tcp_t *handle, const struct sockaddr *addr, uv_connect_cb cb);
static void probe_uv_close(uv_handle_t *handle, uv_close_cb close_cb);

#define pts_http_fetch probe_pts_http_fetch
#define pts_http_fetch_abort probe_pts_http_fetch_abort
#define uv_getaddrinfo probe_uv_getaddrinfo
#define uv_freeaddrinfo probe_uv_freeaddrinfo
#define uv_tcp_connect probe_uv_tcp_connect
#define uv_close probe_uv_close
#include "fetch.c"
#undef uv_close
#undef uv_tcp_connect
#undef uv_freeaddrinfo
#undef uv_getaddrinfo
#undef pts_http_fetch_abort
#undef pts_http_fetch

typedef struct target_endpoint {
  int family; /* AF_INET or AF_INET6 */
  const char *ip;
  int port;
  bool force_self;
  int bound_fd; /* pre-bound socket transferred via uv_tcp_open when force_self is true, else -1 */
} target_endpoint;

static struct {
  target_endpoint targets[2];
  int target_count;
  int connect_calls;
  int self_connects_observed;
  uv_connect_cb real_connect_cb;
  bool current_attempt_forced;
  bool abort_on_retry_close;
  bool aborted_sent;
  double active_id;
  bool finished;
  bool ok;
  char status[16];
  char body[128];
  char err_msg[256];
  char err_code[64];
} probe;

typedef struct deferred_resolve {
  uv_timer_t timer;
  uv_getaddrinfo_t *req;
  uv_getaddrinfo_cb cb;
} deferred_resolve;

static struct addrinfo *make_addrinfo(const target_endpoint *ep) {
  struct addrinfo *ai = calloc(1, sizeof *ai);
  if (ai == NULL) {
    _Exit(2);
  }
  ai->ai_family = ep->family;
  ai->ai_socktype = SOCK_STREAM;
  ai->ai_protocol = IPPROTO_TCP;
  if (ep->family == AF_INET) {
    struct sockaddr_in *sa = calloc(1, sizeof *sa);
    if (sa == NULL) {
      _Exit(2);
    }
    sa->sin_family = AF_INET;
    sa->sin_port = htons((uint16_t)ep->port);
    if (inet_pton(AF_INET, ep->ip, &sa->sin_addr) != 1) {
      _Exit(2);
    }
    ai->ai_addr = (struct sockaddr *)sa;
    ai->ai_addrlen = sizeof *sa;
  } else {
    struct sockaddr_in6 *sa = calloc(1, sizeof *sa);
    if (sa == NULL) {
      _Exit(2);
    }
    sa->sin6_family = AF_INET6;
    sa->sin6_port = htons((uint16_t)ep->port);
    if (inet_pton(AF_INET6, ep->ip, &sa->sin6_addr) != 1) {
      _Exit(2);
    }
    ai->ai_addr = (struct sockaddr *)sa;
    ai->ai_addrlen = sizeof *sa;
  }
  return ai;
}

static void on_resolve_timer_closed(uv_handle_t *h) { free(h->data); }

static void on_resolve_timer(uv_timer_t *t) {
  deferred_resolve *dr = t->data;
  struct addrinfo *head = NULL, *tail = NULL;
  for (int i = 0; i < probe.target_count; i++) {
    struct addrinfo *node = make_addrinfo(&probe.targets[i]);
    if (head == NULL) {
      head = tail = node;
    } else {
      tail->ai_next = node;
      tail = node;
    }
  }
  uv_getaddrinfo_t *req = dr->req;
  uv_getaddrinfo_cb cb = dr->cb;
  uv_close((uv_handle_t *)t, on_resolve_timer_closed);
  cb(req, 0, head);
}

static int probe_uv_getaddrinfo(uv_loop_t *loop, uv_getaddrinfo_t *req, uv_getaddrinfo_cb cb, const char *node, const char *service,
                                const struct addrinfo *hints) {
  (void)node;
  (void)service;
  (void)hints;
  deferred_resolve *dr = calloc(1, sizeof *dr);
  if (dr == NULL) {
    _Exit(2);
  }
  dr->req = req;
  dr->cb = cb;
  uv_timer_init(loop, &dr->timer);
  dr->timer.data = dr;
  return uv_timer_start(&dr->timer, on_resolve_timer, 0, 0);
}

static void probe_uv_freeaddrinfo(struct addrinfo *ai) {
  while (ai != NULL) {
    struct addrinfo *next = ai->ai_next;
    free(ai->ai_addr);
    free(ai);
    ai = next;
  }
}

static void probe_on_connected(uv_connect_t *req, int status) {
  if (probe.current_attempt_forced) {
    if (status != 0) {
      fprintf(stderr, "forced self-connect did not succeed: status=%d (%s)\n", status, uv_strerror(status));
      _Exit(3);
    }
    struct sockaddr_storage local, peer;
    int local_len = (int)sizeof local, peer_len = (int)sizeof peer;
    if (uv_tcp_getsockname((const uv_tcp_t *)req->handle, (struct sockaddr *)&local, &local_len) != 0 ||
        uv_tcp_getpeername((const uv_tcp_t *)req->handle, (struct sockaddr *)&peer, &peer_len) != 0 ||
        !same_endpoint(&local, local_len, &peer, peer_len)) {
      fprintf(stderr, "forced self-connect did not produce local == peer\n");
      _Exit(3);
    }
    probe.self_connects_observed++;
  }
  probe.real_connect_cb(req, status);
}

static int probe_uv_tcp_connect(uv_connect_t *req, uv_tcp_t *handle, const struct sockaddr *addr, uv_connect_cb cb) {
  int idx = probe.connect_calls++;
  bool force = idx < probe.target_count && probe.targets[idx].force_self;
  probe.current_attempt_forced = force;
  probe.real_connect_cb = cb;
  if (force) {
    int fd = probe.targets[idx].bound_fd;
    if (fd < 0) {
      fprintf(stderr, "missing pre-bound socket for forced self-connect\n");
      _Exit(4);
    }
    int err = uv_tcp_open(handle, fd);
    if (err != 0) {
      fprintf(stderr, "uv_tcp_open for forced self-connect failed: %s\n", uv_strerror(err));
      close(fd);
      probe.targets[idx].bound_fd = -1;
      _Exit(4);
    }
    probe.targets[idx].bound_fd = -1; /* ownership transferred to libuv handle */
  }
  return uv_tcp_connect(req, handle, addr, probe_on_connected);
}

static void probe_uv_close(uv_handle_t *handle, uv_close_cb close_cb) {
  uv_close(handle, close_cb);
  if (probe.abort_on_retry_close && close_cb == on_closed_retry && !probe.aborted_sent) {
    probe.aborted_sent = true;
    probe_pts_http_fetch_abort(probe.active_id);
  }
}

/* Allocates and binds a loopback TCP socket on an OS-chosen port, returning both fd and port. */
static int bind_ephemeral_loopback(int family, int *out_port) {
  int fd = socket(family, SOCK_STREAM, 0);
  if (fd < 0) {
    perror("socket");
    _Exit(5);
  }
  struct sockaddr_storage sa;
  memset(&sa, 0, sizeof sa);
  socklen_t len;
  if (family == AF_INET) {
    struct sockaddr_in in;
    memset(&in, 0, sizeof in);
    in.sin_family = AF_INET;
    in.sin_port = 0;
    inet_pton(AF_INET, "127.0.0.1", &in.sin_addr);
    memcpy(&sa, &in, sizeof in);
    len = sizeof in;
  } else {
    struct sockaddr_in6 in6;
    memset(&in6, 0, sizeof in6);
    in6.sin6_family = AF_INET6;
    in6.sin6_port = 0;
    inet_pton(AF_INET6, "::1", &in6.sin6_addr);
    memcpy(&sa, &in6, sizeof in6);
    len = sizeof in6;
  }
  if (bind(fd, (struct sockaddr *)&sa, len) != 0 || getsockname(fd, (struct sockaddr *)&sa, &len) != 0) {
    perror("bind/getsockname");
    close(fd);
    _Exit(5);
  }
  if (family == AF_INET) {
    struct sockaddr_in bound;
    memcpy(&bound, &sa, sizeof bound);
    *out_port = ntohs(bound.sin_port);
  } else {
    struct sockaddr_in6 bound6;
    memcpy(&bound6, &sa, sizeof bound6);
    *out_port = ntohs(bound6.sin6_port);
  }
  return fd;
}

static void copy_pts_string(char *dst, size_t cap, const pts_string *s) {
  if (s == NULL) {
    dst[0] = '\0';
    return;
  }
  size_t n = s->byte_len < cap - 1 ? s->byte_len : cap - 1;
  memcpy(dst, s->bytes, n);
  dst[n] = '\0';
}

static void on_fetch_done(pts_closure *self, bool ok, pts_array *parts, pts_value failure) {
  (void)self;
  probe.finished = true;
  probe.ok = ok;
  probe.status[0] = '\0';
  probe.body[0] = '\0';
  probe.err_msg[0] = '\0';
  probe.err_code[0] = '\0';
  if (ok && parts != NULL && pts_array_length_of(parts) >= 3) {
    copy_pts_string(probe.status, sizeof probe.status, (const pts_string *)pts_array_get_word(parts, 0));
    copy_pts_string(probe.body, sizeof probe.body, (const pts_string *)pts_array_get_word(parts, 2));
  } else if (pts_value_is_object(failure)) {
    const pts_error *e = (const pts_error *)pts_value_as_object(failure);
    copy_pts_string(probe.err_msg, sizeof probe.err_msg, e->message);
    if (e->pts_header == &pts_type_builtin_SystemError) {
      const pts_system_error *se = (const pts_system_error *)e;
      if (pts_value_is_string(se->code)) {
        copy_pts_string(probe.err_code, sizeof probe.err_code, pts_value_as_string(se->code));
      }
    }
  } else if (failure == PTS_VALUE_UNDEFINED) {
    snprintf(probe.err_code, sizeof probe.err_code, "ABORTED");
  }
}

static const pts_type done_closure_type = {.name = "fetch_self_connect_done"};

static void run_case(const char *name, bool secure, const char *host, int port_arg, const target_endpoint *eps, int count, bool abort_on_retry) {
  memset(&probe, 0, sizeof probe);
  for (int i = 0; i < count; i++) {
    probe.targets[i] = eps[i];
  }
  probe.target_count = count;
  probe.abort_on_retry_close = abort_on_retry;

  pts_closure *done = GC_MALLOC(sizeof *done);
  done->type = &done_closure_type;
  done->code = (pts_function)on_fetch_done;

  pts_string *hdrs_arr[] = {pts_string_from_cstr("host"), pts_string_from_cstr(host)};
  pts_array *headers = pts_array_of(&pts_array_types[PTS_FIELD_STRING], hdrs_arr, 2);

  probe.active_id = probe_pts_http_fetch(pts_string_from_cstr("GET"), pts_string_from_cstr(host), (double)port_arg, secure,
                                         pts_string_from_cstr("/n/673"), headers, pts_string_from_cstr(""), false, done);
  uv_run(pts_uv_loop(), UV_RUN_DEFAULT);

  for (int i = 0; i < probe.target_count; i++) {
    if (probe.targets[i].bound_fd >= 0) {
      close(probe.targets[i].bound_fd);
      probe.targets[i].bound_fd = -1;
    }
  }

  if (!probe.finished) {
    fprintf(stderr, "%s: fetch did not finish\n", name);
    _Exit(6);
  }
  if (probe.ok) {
    printf("%s: ok=1 status=%s body=%s connects=%d self=%d\n", name, probe.status, probe.body, probe.connect_calls, probe.self_connects_observed);
  } else {
    printf("%s: ok=0 code=%s msg=%s connects=%d self=%d\n", name, probe.err_code, probe.err_msg, probe.connect_calls, probe.self_connects_observed);
  }
}

static struct sockaddr_storage pack_v4(const char *ip, uint16_t port) {
  struct sockaddr_storage s;
  memset(&s, 0, sizeof s);
  struct sockaddr_in in;
  memset(&in, 0, sizeof in);
  in.sin_family = AF_INET;
  in.sin_port = htons(port);
  inet_pton(AF_INET, ip, &in.sin_addr);
  memcpy(&s, &in, sizeof in);
  return s;
}

static struct sockaddr_storage pack_v6(const char *ip, uint16_t port, uint32_t scope_id) {
  struct sockaddr_storage s;
  memset(&s, 0, sizeof s);
  struct sockaddr_in6 in6;
  memset(&in6, 0, sizeof in6);
  in6.sin6_family = AF_INET6;
  in6.sin6_port = htons(port);
  in6.sin6_scope_id = scope_id;
  inet_pton(AF_INET6, ip, &in6.sin6_addr);
  memcpy(&s, &in6, sizeof in6);
  return s;
}

static void check_same_endpoint_cases(void) {
  struct sockaddr_storage v4a = pack_v4("127.0.0.1", 54321);
  struct sockaddr_storage v4b = pack_v4("127.0.0.1", 54321);
  struct sockaddr_storage v4_diff_port = pack_v4("127.0.0.1", 54322);
  struct sockaddr_storage v4_diff_ip = pack_v4("127.0.0.2", 54321);

  struct sockaddr_storage v6a = pack_v6("::1", 54321, 0);
  struct sockaddr_storage v6b = pack_v6("::1", 54321, 0);
  struct sockaddr_storage v6_diff_scope = pack_v6("::1", 54321, 1);
  struct sockaddr_storage v6_diff_port = pack_v6("::1", 54322, 0);
  struct sockaddr_storage v6_diff_ip = pack_v6("fe80::1", 54321, 0);
  struct sockaddr_storage v6_mapped_a = pack_v6("::ffff:127.0.0.1", 54321, 0);
  struct sockaddr_storage v6_mapped_b = pack_v6("::ffff:127.0.0.1", 54321, 0);

  struct sockaddr_storage other;
  memset(&other, 0, sizeof other);
  other.ss_family = AF_UNIX;

  int l4 = (int)sizeof(struct sockaddr_in);
  int l6 = (int)sizeof(struct sockaddr_in6);
  bool ok = true;
  ok = ok && same_endpoint(&v4a, l4, &v4b, l4);
  ok = ok && !same_endpoint(&v4a, l4 - 1, &v4b, l4);
  ok = ok && !same_endpoint(&v4a, l4, &v4b, l4 - 1);
  ok = ok && !same_endpoint(&v4a, 0, &v4b, l4);
  ok = ok && !same_endpoint(&v4a, 1, &v4b, l4);
  ok = ok && !same_endpoint(&v4a, -1, &v4b, l4);
  ok = ok && !same_endpoint(&v4a, l4, &v4b, -1);
  ok = ok && !same_endpoint(&v4a, l4, &v4_diff_port, l4);
  ok = ok && !same_endpoint(&v4a, l4, &v4_diff_ip, l4);

  ok = ok && same_endpoint(&v6a, l6, &v6b, l6);
  ok = ok && !same_endpoint(&v6a, l6 - 1, &v6b, l6);
  ok = ok && !same_endpoint(&v6a, l6, &v6b, l6 - 1);
  ok = ok && !same_endpoint(&v6a, l6, &v6_diff_scope, l6);
  ok = ok && !same_endpoint(&v6a, l6, &v6_diff_port, l6);
  ok = ok && !same_endpoint(&v6a, l6, &v6_diff_ip, l6);
  ok = ok && same_endpoint(&v6_mapped_a, l6, &v6_mapped_b, l6);
  ok = ok && !same_endpoint(&v6_mapped_a, l6, &v4a, l4);

  ok = ok && !same_endpoint(&v4a, l4, &v6a, l6);
  ok = ok && !same_endpoint(&other, (int)sizeof other, &other, (int)sizeof other);
  if (!ok) {
    fprintf(stderr, "same_endpoint unit check failed\n");
    _Exit(7);
  }
}

int main(int argc, char **argv) {
  if (argc < 4) {
    fprintf(stderr, "usage: self_connect <https_port> <http_port> <has_ipv6:0|1>\n");
    return 2;
  }
  int https_port = atoi(argv[1]);
  int http_port = atoi(argv[2]);
  int has_ipv6 = atoi(argv[3]);

  check_same_endpoint_cases();
  pts_runtime_init(argc, argv);

  /* 1. IPv4 self-connect -> fallback to real HTTPS server on 127.0.0.1 */
  {
    int unused4 = 0, fd = bind_ephemeral_loopback(AF_INET, &unused4);
    target_endpoint eps[] = {
        {AF_INET, "127.0.0.1", unused4, true, fd},
        {AF_INET, "127.0.0.1", https_port, false, -1},
    };
    run_case("https-ipv4-fallback", true, "localhost", https_port, eps, 2, false);
  }

  /* 2. IPv4 self-connect -> fallback to real HTTP server on 127.0.0.1 */
  {
    int unused4 = 0, fd = bind_ephemeral_loopback(AF_INET, &unused4);
    target_endpoint eps[] = {
        {AF_INET, "127.0.0.1", unused4, true, fd},
        {AF_INET, "127.0.0.1", http_port, false, -1},
    };
    run_case("http-ipv4-fallback", false, "localhost", http_port, eps, 2, false);
  }

  /* 3. IPv4 sole self-connect -> ECONNREFUSED */
  {
    int unused4 = 0, fd = bind_ephemeral_loopback(AF_INET, &unused4);
    target_endpoint eps[] = {
        {AF_INET, "127.0.0.1", unused4, true, fd},
    };
    run_case("sole-ipv4-https", true, "127.0.0.1", unused4, eps, 1, false);
  }
  {
    int unused4 = 0, fd = bind_ephemeral_loopback(AF_INET, &unused4);
    target_endpoint eps[] = {
        {AF_INET, "127.0.0.1", unused4, true, fd},
    };
    run_case("sole-ipv4-http", false, "127.0.0.1", unused4, eps, 1, false);
  }

  /* 4. Normal HTTPS and HTTP (no self-connect) */
  {
    target_endpoint eps[] = {{AF_INET, "127.0.0.1", https_port, false, -1}};
    run_case("normal-https", true, "localhost", https_port, eps, 1, false);
  }
  {
    target_endpoint eps[] = {{AF_INET, "127.0.0.1", http_port, false, -1}};
    run_case("normal-http", false, "localhost", http_port, eps, 1, false);
  }

  /* 5. Abort while closing the self-connected socket during retry */
  {
    int unused4 = 0, fd = bind_ephemeral_loopback(AF_INET, &unused4);
    target_endpoint eps[] = {
        {AF_INET, "127.0.0.1", unused4, true, fd},
        {AF_INET, "127.0.0.1", http_port, false, -1},
    };
    run_case("abort-during-retry", false, "localhost", http_port, eps, 2, true);
  }

  /* 6. IPv6 self-connect -> fallback to IPv4 (exact macOS localhost failure shape) and sole IPv6 */
  if (has_ipv6) {
    int unused6 = 0, fd = bind_ephemeral_loopback(AF_INET6, &unused6);
    target_endpoint eps_tls[] = {
        {AF_INET6, "::1", unused6, true, fd},
        {AF_INET, "127.0.0.1", https_port, false, -1},
    };
    run_case("https-ipv6-fallback", true, "localhost", https_port, eps_tls, 2, false);

    fd = bind_ephemeral_loopback(AF_INET6, &unused6);
    target_endpoint eps_http[] = {
        {AF_INET6, "::1", unused6, true, fd},
        {AF_INET, "127.0.0.1", http_port, false, -1},
    };
    run_case("http-ipv6-fallback", false, "localhost", http_port, eps_http, 2, false);

    fd = bind_ephemeral_loopback(AF_INET6, &unused6);
    target_endpoint eps_sole[] = {
        {AF_INET6, "::1", unused6, true, fd},
    };
    run_case("sole-ipv6-https", true, "::1", unused6, eps_sole, 1, false);
  }

  return 0;
}
