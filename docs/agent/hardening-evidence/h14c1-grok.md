# H14c1 grok review — accepted (D-237)

2026-12-05. Implementation `62beaa1bd`. The delta review of that commit returned READY. Neither H14 stash was applied. This accepts H14c1 only.

## What is accepted

`serve({ maxConnections })` is how many connections that server may hold at once, on every loop together. Omission and 0 mean no cap. Any other value must be an integer from 0 through 2147483647. A fraction, NaN, Infinity or a value outside that range throws `RangeError` naming `maxConnections`, with no "milliseconds", before listening. The check is an argument to `pts_http_listen`, so it wins over `EADDRINUSE`. `-0` is an integer and is cap 0.

One `atomic_uint` on the server, `open_connections`, is taken with a weak compare-exchange in `keep_under_cap` after `uv_accept` (Linux) or `uv_tcp_open` (macOS `adopt`). Cap 0 does not touch the counter and does not set `counted`. Past the cap the connection is closed with `uv_close` only. It was never linked and never inserted in the id table, so `close_connection` is not used: that function treats `prev == NULL` as the listener-list head.

The place is given back in `on_closed`, after libuv has closed the descriptor inside `uv_close`. `close_connection` does not subtract. `counted` is cleared once. A rejected connection's `on_closed` does not subtract. A keep-alive connection is one place however many requests it carries. This does not change the listen backlog.

## Review

The first READY quoted a `close_connection` that subtracted before `uv_close`. That is not `62beaa1bd`. The reviewer re-read the file and returned READY for the `on_closed` release. Report: `h14c1-grok-review.md`. The parent compared the quoted functions to disk; they match. No named reproducer ran in this session: the tests were already in the tree, and the RED below is the parent's.

## RED

With `keep_under_cap` forced to `return true`, `TestHTTPServerMaxConnectionsEnforced/threads=1/TLS=false` failed: `past the cap returned HTTP 200 "ok"`. The function was restored. The enforced and global cases then passed (HTTP and HTTPS, threads 1 and 4).

## Suite

On `62beaa1bd`, before these docs. The tree was that commit; after the suite, `git status` shows only `tools/agent/__pycache__/driver.cpython-314.pyc`, which is not part of this change. File hashes were not snapshotted before the run. `pts-bin/pts` is `32bea3a55a745e5ef0d970f1dff245cb8914e8c8b794de6b1dfc147075fea2d7`, the same sha as the H14b3 acceptance: the CLI does not embed `http.c`.

```sh
pgrep -x p || echo "no hung p"
GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 -timeout 40m ./pts/... ./cmd/pts/
```

Exit 0. The command's stderr was empty (`no hung p` is the hung-binary check, not the suite). **6,980 pass / 407 skip / 0 fail** (test events; 10 package passes and 19 package skips). Ten tested packages PASS (`cmd/pts`, `cgen`, `check`, `diagnostic`, `driver`, `frontend`, `lower`, `lsp`, `tests`, `toolchain`). Bench packages and `ir`, `lib`, `numeric` skip as usual.

`TestCorpusMatchesNode` at two path segments: **264 pass / 36 skip**. Corpus log: `300 programs: 269 Node-identical, 8 intentional differences, 23 unsupported, 0 failing`.

The six `TestHTTPServerMaxConnections*` parents passed (26 events), including the sanitizer run. `macos_fetch_burst.pts` stays skipped. Counts: `h14c1-grok-suite-summary.json`. Raw stream: `h14c1-grok-suite.jsonl.gz`.

## CI

**CI: pending**, not polled. This docs commit has no run yet.

## Left open

H14 and H14c stay open. H14c2 is C367 and is not accepted: this machine has no Mac, and a cap does not raise `somaxconn`. H09 stays open. Neither H14 stash was applied.
