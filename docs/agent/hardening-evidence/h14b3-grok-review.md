READY

Commit 98b65b757 (HEAD, tree clean). Server /tmp/h14b3-review-delta/connection_deadlines, built from that tree (PTS_HOME=/home/bryan/projects/parallelscript, PTS_CACHE_DIR=/tmp/h14b3-review-delta/cache). sha256 3b7fc1d9afd0cd3b8e5920ce145f42ee588ea4cef4c6b5b8421d00745b9f79cc. The pre-fix binary was not run. Parent Go tests were not used as evidence.

The first probe's PASS/FAIL lines are wrong. Its parser took the "cubic ..." info row as the socket row, so state printed as "cubic" and several watchers returned on the first sample. The SSRAW blocks below, and a second probe that accepts only a state token, are the measurements. Client SO_RCVBUF was set to 4096 (getsockopt 8192). The server socket was read with `ss -tin dport = :<client-port>`.

TIOCOUTQ on this kernel is unsent+unacked and matches ss Send-Q, not notsent alone. A close() that cannot transmit (window 0) adds 1 byte to Send-Q/notsent and does not reset lastsnd. FIN-WAIT-1 with lastsnd still equal to the original send is the queued FIN, not a send that happened at t=0.

## The three cases that failed on b474cbfcf

All HTTP, PTS_THREADS=1, client never reads. Logs are the program's stdout.

### 1. 256 KiB, writeTimeout 1500, keepAlive 0

Log: listening 42693 / queued /medium. No other line.

t=0.40s (still held; bytes_acked 4096, notsent == Send-Q):

ESTAB 0      258168     127.0.0.1:42693    127.0.0.1:58288
 cubic ... bytes_sent:4096 bytes_acked:4096 ... lastsnd:412 ... notsent:258168

t=2.05s:

FIN-WAIT-1 0      258169     127.0.0.1:42693    127.0.0.1:58288
 cubic ... bytes_acked:4096 ... lastsnd:2060 ... notsent:258169

Finer clock (second probe, time from the queued log): ESTAB Send-Q 260216 at 0.000s, ESTAB Send-Q 258168 at 0.046s, FIN-WAIT-1 Send-Q 258169 notsent:258169 lastsnd:1516 at 1.504s. The 20 ms poll does not move deadline_at. A reset-every-poll bug would still be ESTAB here. CPU during the first hold was 0 ticks over 0.800s (100 Hz).

Same shape: HTTPS threads=1 (0.40 ESTAB Send-Q 257896 notsent 257896; 2.05 FIN-WAIT-1 257897), HTTP threads=4 (258168 then FIN-WAIT-1 258169), HTTPS threads=4 (257896 then FIN-WAIT-1 257897).

### 2. 256 KiB, writeTimeout 5000, keepAlive 400

The idle clock does not close the socket while the body is unacked. The write budget does.

t=0.17s ESTAB Send-Q 258168 notsent:258168 lastsnd:183  (127.0.0.1:35857 -> :50058)
t=0.45s ESTAB Send-Q 258168 notsent:258168 lastsnd:470
t=1.20s ESTAB Send-Q 258168 notsent:258168 lastsnd:1203
t=5.40s FIN-WAIT-1 Send-Q 258169 notsent:258169 lastsnd:5403

HTTPS threads=1 was sampled only through 1.20s: ESTAB Send-Q 257896 notsent 257896 at 0.45s and at 1.20s. The 5s close was not re-sampled on TLS. HTTPS case 1 already left ESTAB on the write budget, on the same timer.

### 3. Pipelined GET /medium then GET /follower, writeTimeout 1500, keepAlive 0, never read

Logs at 0.40s and at 1.85s: ['listening 45677', 'queued /medium']. No `dispatched /follower`. bytes_received 82 (both requests are in the server buffer). Recv-Q 0.

t=0.40s:

ESTAB 0      258168     127.0.0.1:45677    127.0.0.1:33698
 cubic ... bytes_acked:4096 bytes_received:82 ... notsent:258168

t=1.85s:

FIN-WAIT-1 0      258169     127.0.0.1:45677    127.0.0.1:33698
 cubic ... bytes_received:82 ... notsent:258169

HTTPS threads=1: same logs (only queued /medium), 0.40 ESTAB Send-Q 257896, 1.85 FIN-WAIT-1 257897, bytes_received 701. HTTP threads=4: only queued /medium, 0.40 ESTAB 258168 bytes_received 82, 1.85 FIN-WAIT-1 258169.

process() breaks while deadline_phase == DEADLINE_WRITE (http.c:1045). on_written still calls process() when the libuv queue hits 0, and the phase guard holds. Measured, not only read.

## Regressions the fix must not have caused

8 MiB unread, writeTimeout 700, small window. Still ESTAB at 0.010s (Send-Q 1792000, notsent 1789952, bytes_acked 2048) and at 0.047s (Send-Q 1789952). Left ESTAB at 0.693s:

FIN-WAIT-1 Send-Q 1789953 notsent:1789953 lastsnd:702

That is the 700 ms budget (lastsnd is the original send; the FIN is the extra byte and was not transmitted). The old "libuv queue stays non-zero so the timer never arms" failure is gone, and the connection is not closed immediately.

writeTimeout 0, 8 MiB unread for 2s: ESTAB Send-Q 1789952 notsent 1789952 lastsnd 2008. Then the client read status 200, body_len 8388608, sample b'ww'. No poll was required for delivery.

Prompt read, writeTimeout 5000, keepAlive 0. /medium in 0.001s, body 262144. After the budget still ESTAB Send-Q 0, bytes_sent=bytes_acked=262264. /large in 0.086s, body 8388608. After the budget still ESTAB Send-Q 0, bytes_acked 8388729. The write phase released when the peer ACKed. The budget did not close a taken response.

keepAliveTimeout 400, writeTimeout 0, GET / fully read (body b'ok', 2 bytes) at t=0. Then FIN-WAIT-1 Send-Q 1 at 0.427s. The idle clock still exists. The first probe's "left at 0.008s" was the cubic-line parser.

keepAlive 400, writeTimeout 8000, unread /medium. At 1.0s still ESTAB Send-Q 258168 notsent 258168. After the client read the 262144 bytes, Send-Q 0, bytes_acked 262264, then FIN-WAIT-1 Send-Q 1 at 0.426s after the read. Keepalive starts after the kernel count hits zero, not during the hold, and not only at the 8s write budget.

stop() under writeTimeout 1500, small window, unread 2.2s then read.

- /large (libuv queue still non-zero): before stop ESTAB Send-Q 1792000 notsent 1789952. After 2.2s still ESTAB Send-Q 1789952 notsent 1789952 (the write clock did not cut it). Full 8388608 body. /stop returned b'bye'. Server exit 0, stderr empty.
- /medium (already only in the kernel, so queued()==0): stop disarms DEADLINE_WRITE and takes close_idle, not finish_after_queued. After 2.2s FIN-WAIT-1 Send-Q 258169 notsent 258169. The client then read all 262144 of 'm'. close() queued a FIN behind the data; the body was not dropped. /stop b'bye', exit 0, stderr empty.

100 Continue, writeTimeout 400: first bytes `HTTP/1.1 100 Continue\r\n\r\n`. About 1s later ESTAB Send-Q 0, bytes_sent 25. It did not arm the write clock (send_continue does not call arm_write_timeout).

connection: close on /medium, writeTimeout 5000: FIN-WAIT-1 at 0.25s, Send-Q 258188 notsent 258188. Full 262144 body then readable. Matches the claim that connection:close still closes in on_written when the libuv callback runs, without waiting for TIOCOUTQ.

## Holes that were asked about

Poll moving deadline_at. wake_write_poll (http.c:379) reads deadline_at and does not write it. Case 1 left ESTAB at 1.504s (lastsnd 1516) for a 1500 ms budget. The 8 MiB body left at 0.693s (lastsnd 702) for a 700 ms budget. Not extended.

Keepalive while TIOCOUTQ is non-zero, with a positive writeTimeout. Case 2 is still ESTAB with Send-Q 258168 at 0.45s and 1.20s (keepAlive 400). maybe_arm_keepalive returns while phase == DEADLINE_WRITE (http.c:429).

The same is not true when writeTimeout is 0. Measured: writeTimeout 0, keepAlive 400, unread /medium, FIN-WAIT-1 Send-Q 258169 notsent 258169 at 0.396s, log only `queued /medium`. That matches this commit on purpose: D-236 says "writeTimeout 0 does not poll", and the spec says "0 leaves the existing backpressure." arm_write_timeout returns before any ioctl when write_timeout == 0, so the idle clock arms on the libuv callback. strace of that path for 1s showed 0 TIOCOUTQ calls while Send-Q stayed 258168. I am not treating this as a failure of the delta. It is the disabled path, and it is the pre-fix behavior.

Follower parsed during the write phase. Case 3, HTTP and HTTPS, threads 1 and 4: both requests were received (bytes_received 82 / 701) and the follower log never appeared.

writeTimeout 0 starting a poll. strace -f -e ioctl for 1s of an unread /medium: 0 TIOCOUTQ. With writeTimeout 1500 over the same 1s: 50 TIOCOUTQ, one pair 49 us apart (arm, then the immediate on_written once libuv's queue hit 0), then 48 intervals, median 0.0208s, max 0.0220s, one under 5 ms. Not a 0 ms loop. wake_write_poll's ms is 0 only when deadline_at has already passed; the next callback then expires. While the budget remains, ms >= 1 and the poll is min(remaining, 20 ms).

ioctl failure held forever. kernel_unacked returns 0 if uv_fileno fails or ioctl fails or pending < 0 (http.c:366-371). That is fail-open to the libuv queue, which is the old bug on that path, not a permanent hold. The comment says so. Not observed on Linux: the ioctls above returned 0 with the real count.

Stand-in reachable from production. pts_http_unacked_stand_in is a file-scope static, default -1, written only by the phase fixture that includes http.c. In this binary, DWARF at http.c:357 has DW_AT_const_value 18446744073709551615 (-1). nm and nm -D show no symbol. The check is constant-folded. Not reachable from the server that was measured.

## Not measured

macOS. TIOCOUTQ on a non-tty is likely to fail, and the code then fail-opens, so this fix would not hold the write phase there. The spec still lists native-macOS overload as unchecked H14 scope. No macOS host here.

HTTPS case 2 was not sampled at its 5s close. The 0.45s and 1.20s samples show keepAlive 400 did not close it.

## Verdict

READY. The three parent failures are fixed on the server socket, over HTTP and on the HTTPS and threads=4 variants that were fully sampled. The absolute budget still fires for an 8 MiB body, writeTimeout 0 still delivers that body, a prompt reader is not cut, and keepAliveTimeout still closes a connection that has fully read a small response. stop() does not let writeTimeout discard either a libuv-queued 8 MiB body or a kernel-held 256 KiB body.
