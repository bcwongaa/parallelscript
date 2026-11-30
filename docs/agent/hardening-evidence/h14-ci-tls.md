# CI-first TLS fixture repair

2026-10-27. Started before H14b3. No H14b3 runtime, API, or deadline work is included. Not an acceptance of H14b1, H14b2, H13b, H36, or H09.

## Startup receipt

This session's single `gh run list` (limit 15) is the startup query. It is not a poll of an in-progress run.

- Completed run **40381207169**, SHA `b14fa3f46`, PTS **success**. The previous session left this run in progress (`h14b3-startup-ci.json`); this session's startup query is the allowed observation that it finished. No further CI query.
- Completed run **40364867628**, SHA `426c91c95`, PTS **failure**, macOS arm64 only. `TestFetchHTTPSUnderSanitizers/fetch_tls_parallel` at `PTS_THREADS=4` printed the four tallies, then exited 1 with `Uncaught TypeError: fetch failed` before `requests: 1000`. The log has no request index and no nested cause. It does not establish a sanitizer violation. [Failed log](h14-ci-tls-failed-log.gz), [run metadata](h14-ci-tls-run.json).
- Run **40337811057** was the earlier FIN/reset oracle defect, already repaired by `2fa995062`. It is not this failure.

`b14fa3f46` is a docs checkpoint on top of `426c91c95`. Its green run does not prove the macOS failure cannot recur.

## Defect the tests pin

`startTLSLab` used to probe IPv6 with `net.Listen("tcp", "[::1]:0")` and then `Close`. `listen` for a real `[::1]:0` server already reserves `127.0.0.1` on that port (CI run 40220044180). The probe did not. On a host where `localhost` resolves to `::1` first, that temporary listener can accept a client aimed at another test's IPv4 server on the same port number. Closing the probe resets that client. The same order inside `listenIPv6Loopback` (IPv6 `:0` first, then the IPv4 hold) exposes the listener before the hold is known to succeed.

The repair reserves `127.0.0.1` before opening `[::1]`, retries only `EADDRINUSE` (at most 100 candidates), and closes every failed reservation. The capability check uses that binder and closes both sockets. No TLS, HTTP, or compiler source changes.

## Parent execution (2026-10-27, this session)

RED is `go test -overlay /tmp/h14tls-red/overlay.json` with `bindIPv6Loopback` restored to IPv6-first and the current isolation test. `GOMAXPROCS=1 -p 1 -parallel 1`. Exit **1**:

- `TestTLSLabIPv6CandidateDoesNotInterceptExistingServer/allocation` **FAIL**. Log: `bind [::1]:0 -> [::1]:42953`, then `bind 127.0.0.1:42953` `address already in use`, `connected to temporary IPv6 listener: true`, `connection reset by peer`. Before/after IPv4 controls **PASS**.
- `TestTLSLabIPv6CapabilityCheckDoesNotInterceptExistingServer/allocation` **FAIL** the same way (`[::1]:40889`, reset by peer). Before/after controls **PASS**.

GREEN on the IPv4-first binder, same flags:

- `TestTLSLabIPv6CandidateDoesNotInterceptExistingServer` **PASS**. Log: `bind 127.0.0.1:0` first, then `[::1]:36217`, `connected to temporary IPv6 listener: false`, body `n 31`.
- `TestTLSLabIPv6CapabilityCheckDoesNotInterceptExistingServer` **PASS** (`[::1]:46559`, not intercepted, body `n 31`).
- `TestTLSLabIPv6UncontendedListenerServesAndReservesBothFamilies` **PASS**.
- Pre-existing `TestTLSLabIPv6ServerHoldsItsIPv4Port` **PASS** (0.50s).
- `TestFetchHTTPSBatchFailureDiagnostics` **PASS** (5.61s).
- `TestFetchHTTPSEveryLoop` **PASS** (11.75s); stdout still `fetchTLSParallelOutput`, exit 0.
- `go vet ./pts/tests` **PASS**. `gofmt -l` clean on the three Go files.

The diagnostics path logs batch size (50 versus 1000), index, URL, `failure()` (name, message, cause code) and the cause message, then rethrows the same Error. The negative test points `localhost` at the lab's untrusted server and requires `UNABLE_TO_VERIFY_LEAF_SIGNATURE`, the original cause text, and `Uncaught TypeError: fetch failed`. It does not change the success stdout.

This does not prove run 40364867628 failed on this probe. It proves the probe can reset an IPv6-first client, and the next failure of this program will name the batch and the cause.

## Review

**Interrupted-session history (2026-10-27):** a launch that set the Agent `model` field to `fable` was rejected with HTTP 429 (`Usage credits are required for this model`, `claude-fable-5-1`). That was the wrong model argument, not a content refusal, and it is not a blocked gate. The inherited note said a reviewer was relaunched with no model override under grok-4.7; it supplied no completed verdict or final suite. None is inferred here.

**Recovery (2026-10-28):** the inherited four-file test-only change and untracked tests/evidence were inspected, not discarded. The single startup CI query is retained in `h14-ci-tls-startup-20261028.json`: completed runs 40381207169 and 40476996028 at `b14fa3f46` succeeded; historical failed runs remain recorded, not relabelled green. The explicit Agent argument `model: gpt-6.1-sol` was rejected by the tool schema (`Invalid option: expected one of "sonnet"|"opus"|"haiku"|"fable"`), before any agent/provider execution. Named `reproducer` and `reviewer` agents therefore inherit their configured `gpt-6.1-sol` model; the reviewer explicitly confirmed that actual model. No alternative model was selected. Both have isolated worktrees and inspect/design only during the parent's exclusive clean-baseline suite. This is a fresh independent CI-fixture task, not a retry of any provider-refused hardening gate. That session ended before a verdict. None was inferred. The 2026-11-30 completion is below.

## Completion (2026-11-30)

Owner directive: finish this uncommitted fixture before any new hardening task. Parent is grok-4.7. Named `reproducer` and `reviewer` were launched with the Agent alias `opus`, which this session maps to grok-4.7. No other alias was selected. The reproducer used an isolated worktree and did not write the parent tree. The reviewer was read-only and did not re-run tests.

### Startup CI, one query, not polled

[h14-ci-tls-startup-20261130.json](h14-ci-tls-startup-20261130.json). Run **46398041855** at `e67fc3e3c` was in progress and was left. The latest completed PTS run in that list, **40381207169** at `b14fa3f46`, succeeded. Failed run **40364867628** stays a failure. No later CI query.

### Parent execution

RED is `go test -overlay /tmp/h14tls-parent-red/overlay.json` with only `bindIPv6Loopback` restored to `[::1]:0` first, then the IPv4 hold. `GOMAXPROCS=1 -p 1 -parallel 1`. Exit **1**:

- `TestTLSLabIPv6CandidateDoesNotInterceptExistingServer/allocation` **FAIL**. Log: `bind [::1]:0 -> [::1]:37809`, then `bind 127.0.0.1:37809` `address already in use`, `connected to temporary IPv6 listener: true`, `connection reset by peer`. Before/after IPv4 controls **PASS**.
- `TestTLSLabIPv6CapabilityCheckDoesNotInterceptExistingServer/allocation` **FAIL** the same way (`[::1]:40363`, reset by peer). Before/after controls **PASS**.

The isolated reproducer's overlay RED matched: both allocation subtests failed with `connected to temporary IPv6 listener: true` and a reset, and both IPv4 controls passed. Its IPv4-first `TestTLSLabIPv6*` run exited 0.

GREEN on the parent tree, IPv4 first:

- `TestTLSLabIPv6*` **PASS** (0.60s), including both allocation logs `bind 127.0.0.1:0` then `[::1]:<that port>`, `connected to temporary IPv6 listener: false`, body `n 31`.
- `TestFetchHTTPSBatchFailureDiagnostics` **PASS** (7.31s).
- `TestFetchHTTPSEveryLoop` **PASS** (18.96s); stdout still `fetchTLSParallelOutput`.
- `gofmt -l` clean. `go vet ./pts/tests` clean.

This still does not prove run 40364867628 failed on this probe. That log printed the four tallies, then `Uncaught TypeError: fetch failed` before `requests: 1000`, with no index and no cause. The repair removes the IPv6-first accept window. The next failure of this program names the batch and the cause.

### Review

**VERDICT: READY.** No blocking finding and no change required before commit. The reviewer checked the binder, close paths, the isolation test's RED shape, `testing.T` use from the allocator goroutine, the diagnostic catch, and that the dirty tree is tests plus this evidence. Notes, not fixes: a 5s timeout racing `FailNow` in the child goroutine could panic; the stall rewrites only the first bind; the evidence file was unfinished at review time. Neither note was changed. No H14b1, H14b2, H14b3, H13b, H36, or H09 acceptance.

### Full suite

After that review, with no further test or runtime edit: `GOMAXPROCS=4 make build` exit 0, then `GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 -timeout 40m ./pts/... ./cmd/pts/`. Exit **0**. **6,632 pass / 406 skip / 0 fail**. Ten tested packages PASS (`cgen`, `diagnostic`, `check`, `frontend`, `lsp`, `toolchain`, `cmd/pts`, `driver`, `lower`, `tests`). Actual corpus **264 comparisons / 36 skips**. Empty stderr. Elapsed 1056.532 s. **2,122** monitored hashes unchanged during the run (`git ls-files` of `pts`, `cmd/pts`, `docs/SPEC.md`, `docs/GUIDE.md`, `docs/ARCHITECTURE.md`, plus `pts-bin/pts` and the five fixture files). Summary [h14-ci-tls-suite-summary.json](h14-ci-tls-suite-summary.json), stream [h14-ci-tls-suite.jsonl.gz](h14-ci-tls-suite.jsonl.gz) SHA256 `d1269273cc0bc6f2dd930619e058d55985181113d9efd84d1f61b6377f05a52c`. **CI: pending**, not polled. This is local Linux, not a native macOS rerun of 40364867628.
