# H15 grok review

2026-12-07. Read-only. The reviewer did not edit the tree. Commit `c54cd1eaa`. Probe archive: `h15-review1-probes.tar.gz` (sources and transcripts; certs and binaries omitted; no private key).

## Verdict

READY. No correctness or memory-safety defect against D-238 in `c54cd1eaa`. H15 is not accepted by this review: the required four-job suite has not run, and nothing was ticked.

## Findings

None.

## Probes that passed

Server: `/tmp/h15-review1/h15server`, built from current `server.pts` with `/tmp/h15-review1/pts` (`pts 0.7.0 (commit c54cd1eaa, modified; typescript-go 7.0.2)`; "modified" is the pre-existing dirty `tools/agent` pyc, not a source change). Transcripts: `/tmp/h15-review1/out.txt`, `follow-out.txt`, `stop-check.txt`. `TestHTTPHalfClose` and `TestHTTPSHalfClose` were already green earlier in this review (`ok ... 2.690s`) and were not re-run after these probes. The runtime was not modified.

Same-turn vs waiting. Short `Content-Length` plus FIN, `async fetch` returning `new Response("ok")` before any await: one 200 `ok`, `connection: close`, nothing after, one `LOG enter`. `await Promise.resolve()` and `return await Promise.resolve(new Response(...))`: 0 bytes, one enter, signal aborted with `AbortError|This operation was aborted`. An already-fulfilled `Promise.resolve(new Response("sync-promise"))` was same-turn: 200 `sync-promise`. Synchronous throw and a throw after entering the async function: `error()` logged once (`sync-boom`, `async-boom`), 0 bytes, process stayed up. `text()` and `json()` on a short prefix (`{"a":1` with a larger `Content-Length`): reject `AbortError` / `The connection was closed.`, signal aborted, not `SyntaxError`, 0 bytes. A handler that does not read the body saw `aborted=false` and wrote 200 `aborted=false`.

Complete vs cut. `Content-Length` equal to the bytes sent, then FIN: `text()` resolved `"hello"`, `json()` resolved. `Content-Length: 0` and a GET with no length: `text()` resolved `""`. A POST with neither `Content-Length` nor `Transfer-Encoding` and extra bytes `hello` was an empty body (`len=0`), not the failed-body path.

Pipelining and smuggling. Keep-alive 200, then a second short body plus FIN: two 200s, second `connection: close`. One read with a complete request pipelined with a truncated one: both 200s when the follower returns in-turn; when the follower awaits, the first 200 `ok` is kept and the second is dropped with the signal aborted. A truncated body whose bytes look like a second request (`Content-Length: 80` containing a `GET`): one dispatch only. The same held for a 200 KiB first body and a 6 MiB first body (`"G".repeat(6*1024*1024)`): full body (`g=6291457` is the body plus the `G` in `GMT`; `giant-inturn` is 6291458, two `Date` headers), awaiting follower dropped, in-turn follower written. A 4 KiB `TCP_WINDOW_CLAMP` did not cut those bodies.

Chunked. Incomplete last chunk, missing terminal `0`, unfinished chunk-ext, trailers started but not finished: one `text()` `AbortError`, 0 bytes. Complete chunked body and finished trailers: `text:hello`. Non-hex size and a bad chunk-ext: 400, no fetch. A chunk size claiming 64 MiB (`4000000`) plus two bytes: one 200, RSS and VmSize unchanged (5460 / 19312 kB).

Limits and deadlines. `Content-Length` 64 MiB and FIN with no body: one dispatch, response body was the RSS figure `5480448`, RSS/VmSize delta 0. `Content-Length` 67108865: 413, no log, no allocation. Unfinished headers: no fetch. Both `Content-Length` and `Transfer-Encoding`, either order: 400, no fetch. `Expect: 100-continue` with FIN before any body, including after reading the 100: `100` then one 200 `ok`. Client held a partial body for 700 ms with `requestTimeout` 250: no fetch. FIN before the deadline: one 200, still one enter 500 ms later. Forty trials (sleep 15–35 ms vs 250 ms) were 0 / 40 / 0 (zero / one / more enters). Thirty tighter trials (`requestTimeout` 80, sleep 60–147 ms, then 120 ms more): 23 / 7 / 0. Never two fetches.

Other ends. TLS close_notify after a short body: 200 `ok` and no further HTTP bytes (TLS 1.3; the alert is not a visible content-type 21 record). Reset during the handshake: no fetch. RST after a short body: one enter, no crash, fd count 12→12, the next request 200. Two hundred truncated connections then a normal request: `bad=0`, fds 12→12. `maxConnections` released the slot after a truncated response; two `/hold` handlers blocked a third until they finished. HTTP/1.0 short body: 200. HEAD with a spurious short `Content-Length`: 200, `content-length: 2`, body length 0 (the probe's `short-body` line is the client expecting a body). GET with a spurious short `Content-Length`: one 200, `aborted=false`. `reusePort` with `PTS_THREADS=4`: 20/20 `aborted=false`.

Write budget. An earlier 300 ms client read of a 2 MiB body stopped at 1793908 bytes and is not a server cut. The follow-up, with a 2 s read, got 2097292 bytes for the truncated 2 MiB response and 2097273 for a normal GET, with `writeTimeout` 800 and 0. By 50 ms the socket was LAST_ACK (`st=09`) with the body in the kernel tx queue. A pipelined 200 KiB keep-alive response plus an in-turn truncated follower was delivered whole (204800 `B`s plus 200 `ok`) under a 4 KiB window.

`stop`. Truncated in-turn `stop()` and `stop(true)` wrote 200 `stopped` / `stopped-true` and the process exited 0 within a few milliseconds. `stop(true)` then `await Promise.resolve()` wrote 0 bytes, logged the abort, and exited 0. Returning `undefined` on a truncated body logged `error-handler Expected Response, got undefined`, wrote 0 bytes, and did not crash. On a full request the same error response was written and the connection stayed open (pre-existing keep-alive behavior, not this path).

Bun 1.4.3, recorded only where D-238 cites it. In-turn short body: 200 `ok` and EOF, same as PTS. `text()` and `json()` on a prefix: `AbortError` `The connection was closed.`, 0 bytes, same as PTS. Bun also wrote the awaited response and a sync-throw 500, and it wrote both responses in the pipeline-await case. D-238 says those waiting answers are dropped. PTS drops them. That is not a failure.

## Residuals

Not blockers. C367 (macOS burst) and streamed bodies are unchanged. Bun writes an awaited response and a sync-throw 500; D-238 drops both because they are not a `Response` returned in the turn (`failed()` is async, and microtasks run after the close decision). `signal.reason` on abort is the default `This operation was aborted`; `text()`/`json()` use `The connection was closed.`, which is the message D-238 names. A non-reading in-turn handler observes `signal.aborted === false`; the abort is applied when the handler yields and `lost()` disconnects. `offer_truncated` does not bail out on `DEADLINE_WRITE` (it stops that timer and dispatches). The previous response was still delivered intact in the probes above, including the 6 MiB body. A request with neither `Content-Length` nor `Transfer-Encoding` is an empty body. ASan was not run.

Probe tarball: `/tmp/h15-review1-probes.tar.gz`. `/tmp/h15-review1-done` is touched. `pgrep -x p` and `pgrep -x h15server` were empty at the end of the review.
