# H14b2 grok review — accepted (D-232)

2026-12-02. Grok-4.7 executed the original H14b2 wording against `31dd27a27`. This is not a provider refusal. The 2026-10-27 gpt content flag stays recorded in `h14b2.md` and is not a verdict. Stash `0146546c19aa54b00858fd6f0000f206da16c57a` was not applied.

## What is accepted

`serve({ requestTimeout })` is milliseconds, default **300000**, a finite integer **0..2147483647**. Omission uses the default. `0` disables it. Any other value throws `RangeError` naming `requestTimeout` before listening. Negative zero is an integer and is not `< 0`, so it disables; that is the same `Number.isInteger` rule as the other deadline options.

The clock is absolute. It starts with the header clock (adoption for the first request, the first byte of each later one) and is not refreshed by body bytes or `100 Continue`. It stops when the request is fully received, before the handler. While headers are incomplete, the earlier of `requestTimeout` and `headersTimeout` wins, and expiry closes with no response and no dispatch. An incomplete body at expiry closes the same way. The deadline does not apply during the handler or while a response is queued.

One connection-owned libuv timer represents the earlier enabled header or request deadline. Both timestamps come from one `uv_hrtime()` sample. Complete headers keep the original request timestamp and do not resample. A pipelined follower already parsed into an incomplete body behind queued output starts its request-only budget after that output drains, and its own `100 Continue` waits for the same drain. That interim write does not postpone expiry. This is D-231, not Node `requestTimeout` parity, despite the same default number.

## Review

The isolated reviewer returned **READY**. It did not edit the tree. It ran the clock fixture in release and under ASan/UBSan, a fake-clock probe, a threads=1 leaf subset, and `pts emit-c`. It did not run the full suite, most threads=4 cells, or a 300-second wait for the default.

The reviewer's worktree was removed by the harness before a byte compare. The parent recompiled the same probe with `#include` pointed at main's `pts/runtime/src/http.c` (the only difference) and the reviewer's already-built static libraries. Stdout matched:

```
late-interim chunked=0 jump_at=3 closed=1 continued=0 writes=0 calls=0 reads=4 now=1001000001 deadline=1001000000
late-interim chunked=0 jump_at=4 closed=1 continued=0 writes=0 calls=0 reads=4 now=1002000002 deadline=1002000001
late-interim chunked=1 jump_at=3 closed=1 continued=0 writes=0 calls=0 reads=4 now=1003000003 deadline=1003000002
late-interim chunked=1 jump_at=4 closed=1 continued=0 writes=0 calls=0 reads=4 now=1004000004 deadline=1004000003
late-dispatch chunked=0 closed=1 writes=0 calls=0 reads=4
late-dispatch chunked=1 closed=1 writes=0 calls=0 reads=4
late-error closed=1 writes=0 reads=4
body-and-continue origin=2007000007 unchanged through progress and continue completion
queued-follower armed_at=8007000007 continue_writes=1
disabled-request stayed disarmed across body progress
idle-then-fresh header_at=22607000007 request_at=23007000007
probe passed
```

C377: time crossing the deadline after `process` enters and before `100 Continue` closes with `continued=0`, `writes=0` and `calls=0`, for Content-Length and chunked, on the header-scan read and on the continue read. C378: while `queued_bytes` is held, the follower is not armed and no continue is written; after the drain it arms (`armed_at=8007000007`) and writes one continue. The probe source and that stdout are in `h14b2-grok-probes.tar.gz`. The linked probe binary is not archived: it contains mbedtls's `PRIVATE KEY` bytes.

Omitted `requestTimeout` lowers to `deadlineOption(..., 300000.0, "requestTimeout")` with the field left `PTS_VALUE_ABSENT`. `requestTimeout: 0` lowers to `pts_value_from_number(0.0)` on that field. The reviewer did not wait out the 300-second default; the undefined-default leaf only shows the connection survives 1200 ms, which a 300000 ms budget must.

The reviewer's leaf script (threads=1, a subset) passed in 38.5 s. The parent then ran the full selector, which the reviewer did not:

```sh
PTS_CACHE_DIR=/tmp/h14b2-parent-verify/cache GOMAXPROCS=1 go test -count=1 -timeout 25m -json ./pts/tests/ -run '^(TestHTTPServerRequestDeadline|TestHTTPSServerRequestDeadline)'
```

**154 pass / 0 fail / 0 skip**, including clock boundaries, HTTP and HTTPS, and threads 1 and 4. Raw stream: `h14b2-grok-deadline.jsonl.gz`.

## Suite

On `31dd27a27`, before these docs:

```sh
GOMAXPROCS=4 make build
GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 -timeout 40m ./pts/... ./cmd/pts/
```

Both exited 0. Build stderr and suite stderr were empty. **6,871 pass / 407 skip / 0 fail** (test events; the JSONL also has 10 package passes and 19 package skips). Ten tested packages PASS (`cmd/pts`, `cgen`, `check`, `diagnostic`, `driver`, `frontend`, `lower`, `lsp`, `tests`, `toolchain`). Bench packages and `ir`, `lib`, `numeric` skip as usual. The 154 new deadline events are the difference from H14b1's 6,717.

`TestCorpusMatchesNode` at two path segments: **264 pass / 36 skip**. Corpus log: `300 programs: 269 Node-identical, 8 intentional differences, 23 unsupported, 0 failing`. Same differential counts as the H14b1 acceptance.

11,817 files under `pts`, `cmd/pts`, `README.md`, `docs/SPEC.md`, `docs/GUIDE.md` and `docs/DECISIONS.md` (excluding `pts/third_party`) hashed identical before and after the suite. `pts-bin/pts` stayed `a6ca3a1f3fed9975aeebd0e85c3b5f8ddea2341b78c5b9701fd4bbf9a7101ca0`. These acceptance docs are after that freeze. Counts: `h14b2-grok-suite-summary.json`. Raw stream: `h14b2-grok-suite.jsonl.gz`.

## CI

**CI: pending**, not polled. Startup run **46475055771** (`31dd27a27`) concluded cancelled because the macOS arm64 job had zero steps. PTS tests (Linux) and PTS tests (Linux arm64) succeeded, as did VS Code and Upstream. That is not a test failure. This docs commit has no run yet.

## Left open

H14, H14b, H14b3, H14c and H09 stay open. H09b5c stays deferred. No idle, keepalive or write deadline, no connection cap, and no native-Mac C367 fix is claimed. Neither H14 stash was applied.
