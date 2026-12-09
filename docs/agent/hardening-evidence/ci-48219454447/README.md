# CI run 48219454447: `TestHTTPSServerOptions` EADDRINUSE

2026-12-09, claude-opus-5-5, found at the session's startup CI check. Run 48219454447 (`13c9f3a08`) failed two tests:

- `TestCompilerFailsCleanly` on both Linux jobs: the five C248 tests in `needsNarrowing`. Already fixed in `e68e1f0ed`, whose run 48226746847 passed every Linux job, upstream and VS Code (macOS cancelled, no runner).
- `TestHTTPSServerOptions` on the x86-64 job only: every case printed what it should, then the program's last `serve` on `FREE_PORT` threw `listen EADDRINUSE: address already in use 127.0.0.1:38721` (`http/serve_tls_options.pts:137`).

## Cause

`freePort` bound `127.0.0.1:0` and closed the listener, so the port came from the kernel's ephemeral range (Linux 32768–60999; bind(0) prefers odd ports). The program runs for seconds and binds that port at its end. Meanwhile, every parallel test's server binds port 0 from the same range, and every client connect also takes a port from it. Any one of them can be given the port in between. The program can't tell that apart from a case that left the port bound, which is what the line checks.

## RED (unchanged code, `e68e1f0ed`, snapshot `/tmp/h17a-snap2`)

`hog.go` waits for the program (`pgrep -x http_serve_tls_`), then binds `127.0.0.1:0` until the kernel hands out an even port, holding every odd one, as parallel servers would over time:

```sh
/tmp/h17a/portflake/hog > red-hog.txt & 
GOMAXPROCS=2 go test -count=1 -timeout 15m -run '^TestHTTPSServerOptions$' ./pts/tests/ -v
```

Exit 1, the CI failure exactly (`red.log`, `red-hog.txt`): `FREE_PORT 39791: held 7057 odd ports, took FREE_PORT: true`, then `Uncaught Error: listen EADDRINUSE: address already in use 127.0.0.1:39791`.

## Fix and GREEN

`freePort` now picks a port between 20000 and 31999, outside the range (read from `/proc/sys/net/ipv4/ip_local_port_range` on Linux; macOS's default 49152–65535 otherwise), that it can bind. No port-0 bind or connect is given that port. If the range covers every candidate, it falls back to the old way. The same command on the main tree with the fix (`green.log`, `green-hog.txt`): `FREE_PORT 23340 … took FREE_PORT: false`, `--- PASS`, exit 0.
