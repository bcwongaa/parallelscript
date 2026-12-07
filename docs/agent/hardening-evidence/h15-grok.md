# H15 grok review — accepted (D-238)

2026-12-08. Implementation `c54cd1eaa`. The review of that commit returned READY. Neither H14 stash was applied. This accepts H15 only.

## What is accepted

A client that ends the connection after complete headers and before the body is one `fetch`. TCP cannot tell `SHUT_WR` from a full close, and a TLS close_notify is the same end. `text()` and `json()` reject with AbortError, message `The connection was closed.` The bytes that arrived are not a successful body. A `Response` returned in that turn is written, then the connection closes. A response that waits, including the 500 from that rejection, is dropped. No Node trailing 400. An unfinished header is not dispatched. A request deadline that expires while the client is still connected does not call `fetch`. A `Content-Length` above 64 MiB is still 413. A `Content-Length` of 64 MiB with fewer bytes dispatches once and is not buffered. Not streamed bodies. D-163 still drops a late answer for a request the handler already has.

## Review

Report: `h15-grok-review.md`. Probe archive: `h15-review1-probes.tar.gz` (sources and transcripts; no private key). The parent replay of those probes matched the review. Bun 1.4.3 writes an awaited response, a sync-throw 500, and both responses in the pipeline-await case. D-238 drops those. That difference is recorded, not a failure.

## Suite

The first required suite, on `c54cd1eaa`, was **6,983 pass / 407 skip / 1 fail**. The failure was `TestMacOSAndLinuxUseSeparateArchivesWithTheSameCompiler`: `fork/exec` of a just-written compiler script returned `text file busy` (Go issue 22315). Not an H15 failure. Eight immediate retries can all finish before the fork that still holds the write descriptor is scheduled. `aab6ef91c` tries 16 times and waits a millisecond between misses. A binary that stays busy still returns ETXTBSY. A cancelled context returns during that wait. The review of that delta was READY. Under `taskset -c 0,1`, the new test failed before the wait and passed 16 times after it.

The suite below is on `aab6ef91c`, before these docs. `git status` after it shows the pre-existing `tools/agent` pyc and these evidence files, nothing under `pts/` or `cmd/pts/` that the suite could have rewritten. 11,824 monitored hashes of `pts`, `cmd/pts` (excluding `third_party` and `__pycache__`), `docs/SPEC.md`, `docs/GUIDE.md` and `docs/DECISIONS.md` were identical before and after.

```sh
pgrep -x p || echo "no hung p"
GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 -timeout 40m ./pts/... ./cmd/pts/
```

Exit 0. Stderr empty. Node v24.21.0. **6,985 pass / 407 skip / 0 fail** (test events; 10 package passes and 19 package skips). Ten tested packages PASS (`cmd/pts`, `cgen`, `check`, `diagnostic`, `driver`, `frontend`, `lower`, `lsp`, `tests`, `toolchain`).

`TestCorpusMatchesNode` at two path segments: **264 pass / 36 skip**. Corpus log: `300 programs: 269 Node-identical, 8 intentional differences, 23 unsupported, 0 failing`.

Raw stream: `h15-grok-suite.jsonl.gz`.

## CI

**CI: pending**, not polled. At the start of the suite, the PTS run for `aab6ef91c` (47874625832) was in progress. The PTS run for `c54cd1eaa` had been cancelled, superseded by the later push. This docs commit has no run yet.

## Left open

H14, H14c and H14c2 (C367, no Mac here). H09. Streamed bodies. `signal.reason` stays the default abort message; `text()` and `json()` carry `The connection was closed.` A non-reading in-turn handler can still see `signal.aborted === false`. Do not pop the H14 stashes.
