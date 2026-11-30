# H14b1 grok review — accepted (D-231)

2026-12-01. Grok-4.7 executed the original H14b1 wording. This is not a provider refusal. The 2026-10-27 gpt content flag stays recorded in `h14b1.md` and is not a verdict. The stash `10a9bee94781d3dc966de765deca726ecfb4b88d` was not applied.

## RED

On the tree before this fix, `stop()` treated a keep-alive connection as idle once `busy` was clear, even while libuv still held the answer. An 8 MiB keep-alive body arrived short: HTTP 2,634,119 / 8,388,608, HTTPS 2,539,365 / 8,388,608.

A 2 MiB body with the client's `SO_RCVBUF` at 4096 is only partly accepted by the kernel, so `draining` stays false. The parent read exactly 1,793,927 bytes, status 200, `unexpected EOF`. The first review reproduced that cut with `write` of 2,097,273 returning 1,794,048, then `close`.

That review also found that `stop(true)` dropped a same-turn response unless `fetch` had already fulfilled a promise. A non-async `return new Response(...)` and `return Promise.resolve(new Response(...))` wrote nothing. A real `await` before the return correctly aborted.

## Fix

A connection is idle for `stop()` only when it has no request still with the program and the write queue is empty. Otherwise the queued answer is written, then the connection closes. HTTPS uses the same `close_idle` close_notify an idle close already sends, and only once `queued` is 0. `stop(true)` aborts a handler that has not answered. If a previous answer is still queued, the abort waits for that queue and does not `uv_close` immediately. A client reset still closes at once.

`process` does not dispatch a follower while `close_when_drained` is set, and bytes read after that are not parsed. A plain socket's unread client bytes are discarded before the final close so the close is not a RST that drops the unacked answer.

A same-turn return is delivered when it is a `Response`, a fulfilled promise, or a pending promise already queued to adopt a fulfilled promise. Running the microtask queue is not how that is detected: a yielded `await` stays aborted. `pts_promise_if_adopting_fulfilled` only looks at the current thread's queue.

No new timer. Handshake, header, backpressure and listen-queue behavior are unchanged. A client that never reads can hold the connection until it disconnects; bounding that wait is H14b3.

## Review and suite

The resumed reviewer rebuilt `/tmp/h14b1-rereview/pts` from this tree and returned READY. Executed, not only read:

- 2 MiB, `SO_RCVBUF` 4096: `write` of 2,097,273 returned 1,794,048, then `write` of 303,225, then `close`. The client got all 2,097,152 `q` and a clean EOF. `stop(true)` beside an in-flight `/hold` logged the abort and not the late body. `stop(false)` wrote the same two chunks and did not abort.
- A non-async `return new Response`, an async `return new Response`, and `return Promise.resolve(new Response(...))` were delivered. `await` then return aborted, with no wire bytes.
- Those returned bodies were still delivered when a previous 2 MiB answer was only partly in the kernel.
- A buffered follower on an 8 MiB answer was not dispatched. The body was complete, including HTTPS `close_notify`.
- A follower written after `stop`, while the libuv queue was still non-empty, was not dispatched, for both the 2 MiB window and the 8 MiB body.
- An idle keep-alive connection stayed open after its small response and got EOF when `stop(false)` ran.
- A client reset (`SO_LINGER` 0) after `stop(true)`, with the answer still queued and a follower in flight, still aborted and the process exited 0.
- HTTPS, same 4 KiB window, in-flight follower: `write` of 2,099,982 returned 1,792,000, then `write` of 307,982, then `close`. Full body, abort, no late body, TLS 1.2 unwrap saw `close_notify`.
- `PTS_THREADS=4` and `H14_REUSE_PORT=1`, three runs of that window: full body, aborted, no late body.

One early short body was the probe writing the follower after the queue had already drained. Repeating the write while the queue was non-empty delivered the whole answer. That was the probe, not the server.

The parent ran `TestHTTPQueuedStop`: 15/15 pass. The sibling HTTP and HTTPS server tests, including the sanitized lifecycle run, passed. The reviewer did not run the Go test binary.

Required four-job suite, before the `stop_listening` comment and these docs: **6,717 pass / 407 skip / 0 fail**, ten packages PASS, corpus 264 / 36, empty stderr. The six source and test files hashed the same before and after that suite. After it, only the `stop_listening` block comment changed. **CI: pending**, not polled.

## Left open

H14, H14b, H14b2, H14b3 and H09 stay open. H14b2's stash was not applied. No new timeout option is claimed. A client that never reads is still unbounded until H14b3.
