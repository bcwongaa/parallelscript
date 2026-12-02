# H14b3 grok review — accepted (D-236)

2026-12-03. Grok-4.7 executed the original H14b3 wording. The first review of `b474cbfcf` returned NOT READY: `writeTimeout` ended when libuv's write queue hit zero, which is the kernel accepting the bytes, not the client. `98b65b757` holds the write phase until `TIOCOUTQ` is also zero. The delta review of that commit returned READY. Neither H14 stash was applied.

## What is accepted

`serve({ keepAliveTimeout, writeTimeout })` is milliseconds. `keepAliveTimeout` defaults to **5000**. `writeTimeout` defaults to **0** (disabled). Each is a finite integer **0..2147483647**. Any other value throws `RangeError` naming the option before listening. These are D-231, not Bun's second-resolution `idleTimeout`.

One connection-owned libuv timer carries the phase (`handshake`, `request`, `write`, `keepalive`, or none). `keepAliveTimeout` starts only after a keep-alive response is fully taken, and stops at the next request's first byte. It does not run during headers, a body, a handler, or a queued write. `writeTimeout` starts when response bytes are queued (`100 Continue` does not arm it) and does not move as bytes leave. While it is positive, "taken" means libuv's queue is empty **and** the kernel's unacknowledged count is zero (`TIOCOUTQ` / `SIOCOUTQ`, `write_seq - snd_una`, the same number as `ss` Send-Q). The same timer polls that count every 20 ms, or the time left, whichever is sooner, without writing `deadline_at`. If the budget elapses with bytes still held, the connection closes without a flush. If both counts hit zero first, the write phase ends, reading resumes, a buffered follower may be parsed, and only then may keepalive arm.

`writeTimeout` 0 does not poll and does not call `TIOCOUTQ`. Keepalive then still arms when libuv's callback runs, even if Send-Q is full. That is the disabled path, measured (0 `TIOCOUTQ` calls, idle close at 0.396 s with Send-Q still full). `connection: close` still closes in the libuv write callback, without waiting for `TIOCOUTQ`. An ioctl or `uv_fileno` failure returns 0 (fail-open to the libuv queue, not a permanent hold). macOS was not measured; a failing `TIOCOUTQ` would fail open there. Native-macOS overload stays H14c (C367).

Handshake, request and write expiry close without flushing. Keepalive expiry uses the idle close (best-effort close_notify). `stop()` disarms both clocks, so a queued answer is still written.

## Review

The isolated reviewer of `98b65b757` returned **READY**. Report: `h14b3-grok-review.md`. It did not edit the tree. Its server was `/tmp/h14b3-review-delta/connection_deadlines`, sha256 `3b7fc1d9afd0cd3b8e5920ce145f42ee588ea4cef4c6b5b8421d00745b9f79cc`, built with `PTS_HOME` at this tree. The first probe's PASS/FAIL lines are discarded: that parser treated the `cubic` info row as the socket row. The report's `ss` rows, and a second probe that accepts only a state token, are the measurements.

On that server, client `SO_RCVBUF` 4096, never reading:

- 256 KiB, `writeTimeout` 1500, `keepAliveTimeout` 0. ESTAB Send-Q 258168 at 0.40 s (`bytes_acked` 4096). FIN-WAIT-1 Send-Q 258169 at 1.504 s (`lastsnd` 1516). Log only `queued /medium`. Same shape on HTTPS and on threads 4 (TLS Send-Q 257896, then 257897).
- 256 KiB, `writeTimeout` 5000, `keepAliveTimeout` 400. ESTAB Send-Q 258168 at 0.17 s, 0.45 s and 1.20 s. FIN-WAIT-1 at 5.40 s (`lastsnd` 5403). HTTPS was sampled through 1.20 s only (still ESTAB, Send-Q 257896). The 400 ms idle clock did not close it.
- Pipelined `/medium` then `/follower`, `writeTimeout` 1500. Both requests were buffered (`bytes_received` 82; HTTPS 701). Log never contained `dispatched /follower`. FIN-WAIT-1 at 1.85 s. HTTP threads 4 the same.

Also measured, and consistent with the claim: an unread 8 MiB body with `writeTimeout` 700 left ESTAB at 0.693 s (`lastsnd` 702); `writeTimeout` 0 held an unread 8 MiB body for 2 s and then delivered 8388608 bytes, with 0 `TIOCOUTQ` calls; a prompt read of `/medium` (262144 bytes) and `/large` (8388608) stayed ESTAB with Send-Q 0 after a 5000 ms budget; `keepAliveTimeout` 400 after a fully read `ok` was FIN-WAIT-1 Send-Q 1 at 0.427 s; after a held `/medium` was finally read (`writeTimeout` 8000, `keepAliveTimeout` 400), the idle close was 0.426 s after the read, not during the hold; `stop()` under `writeTimeout` 1500 did not cut an 8 MiB libuv-queued body (full 8388608, `/stop` body `bye`, exit 0) and a kernel-held 256 KiB body was still fully readable after `stop` disarmed; `100 Continue` did not arm (25 bytes, Send-Q 0); `connection: close` was FIN-WAIT-1 at 0.25 s with Send-Q 258188 and the body was then readable. The poll was 50 `TIOCOUTQ` calls in 1 s, one pair 49 µs apart, then a median interval of 20.8 ms. CPU was 0 ticks over 0.800 s during a hold. The stand-in `pts_http_unacked_stand_in` is a file-scope static, default −1, constant-folded in that binary (DWARF `const` −1, no ELF symbol).

Not measured: macOS; the HTTPS case-2 close at 5 s.

The parent replayed the three cases against that same binary (`ss -tin dport = :<client-port>`, state token only):

```
case1 writeTimeout 1500 keepAlive 0
t=0.4 ESTAB Send-Q 258168
t=2.1 FIN-WAIT-1 Send-Q 258169
log listening / queued /medium
case2 writeTimeout 5000 keepAlive 400
t=1.2 ESTAB Send-Q 258168
log listening / queued /medium
case3 pipelined follower writeTimeout 1500
t=0.5 ESTAB Send-Q 258168
log listening / queued /medium
```

No `dispatched /follower`.

## Suite

On `98b65b757`, after `GOMAXPROCS=4 make build`, before these docs:

```sh
GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 -timeout 40m ./pts/... ./cmd/pts/
```

Exit 0. Stderr empty. **6,953 pass / 407 skip / 0 fail** (test events; 10 package passes and 19 package skips). Ten tested packages PASS (`cmd/pts`, `cgen`, `check`, `diagnostic`, `driver`, `frontend`, `lower`, `lsp`, `tests`, `toolchain`). Bench packages and `ir`, `lib`, `numeric` skip as usual. The 82 extra pass events against H14b2's 6,871 are this slice's tests, including the three kernel-ack regressions and the `write-drain` phase mode (release and ASan/UBSan).

`TestCorpusMatchesNode` at two path segments: **264 pass / 36 skip**. Corpus log: `300 programs: 269 Node-identical, 8 intentional differences, 23 unsupported, 0 failing`.

11,820 files under `pts`, `cmd/pts`, `README.md`, `docs/SPEC.md`, `docs/GUIDE.md` and `docs/DECISIONS.md` (excluding `pts/third_party`) hashed identical before and after the suite. `pts-bin/pts` stayed `32bea3a55a745e5ef0d970f1dff245cb8914e8c8b794de6b1dfc147075fea2d7`. These acceptance docs are after that freeze. Counts: `h14b3-grok-suite-summary.json`. Raw stream: `h14b3-grok-suite.jsonl.gz`.

## CI

**CI: pending**, not polled. This docs commit has no run yet.

## Left open

H14 and H14c stay open. H14b is accepted because H14b1, H14b2 and H14b3 each are. H09 stays open. No connection cap and no native-Mac C367 fix is claimed. Neither H14 stash was applied.
