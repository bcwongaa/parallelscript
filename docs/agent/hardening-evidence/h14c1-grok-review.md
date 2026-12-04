# H14c1 grok review

2026-12-05. Read-only. The reviewer did not edit the tree and did not compile. The required suite was already running.

## First reading, withdrawn

The first READY described `release_connection` at the start of `close_connection`, and said `PROGRESS.md` was wrong to put the release in `on_closed`. That reading was a mid-edit snapshot. Commit `62beaa1bd` does not subtract in `close_connection`.

## Delta, the verdict

**READY** for `62beaa1bd`. Re-read from disk.

`close_connection` marks `closing`, stops the timer, unlinks, and `uv_close`s with `on_closed`. It does not subtract. `on_closed` is the only call to `release_connection`. `counted` is cleared first, so a second call would not subtract, and libuv runs the close callback once.

Cap 0 and the reject path never set `counted`. Their `on_closed` does not subtract. A rejected connection is `calloc`'d (`roots`, `tls` and `in` are NULL). `GC_free(NULL)` returns immediately. `release_connection` returns before it touches `listener`. The reject path does not call `close_connection`, so it does not unlink a connection that was never linked.

libuv closes the TCP descriptor inside `uv_close` (`uv__stream_close`) before `uv_close` returns. `on_closed` runs later, from `uv__run_closing_handles`. During that window the descriptor is already gone and the count is still held, so another loop cannot take the place while the old descriptor is open. Open counted descriptors stay at or below the cap. A rejected connection is closed before its accept callback returns. The loop stays alive while the handle is closing, so the callback runs and the place is not leaked.

The parent compared those functions to `pts/runtime/src/http.c` on disk. They match.

## Residuals, not blocking

- C367 is untouched. The listen backlog is still `BACKLOG`. The macOS adopt path calls `start_connection`, but it was not executed on a Mac.
- A per-loop cap can pass the global burst about 1 time in 16k for 8 connections and 4 listeners if the reuseport hash is uniform. `threads=1` cannot tell per-loop from global. `threads=4` can, and those cases passed.
- ASan/UBSan is plain HTTP only, with leak detection off, as in the other HTTP sanitizer runs. The descriptor check is what would catch a rejected connection that kept its socket.
- `untilServed` treats a stall past its budget as "accepted and left open". That budget is the same shape as the other HTTP tests.

C367 stays H14c2.
