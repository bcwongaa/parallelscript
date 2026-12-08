# CI run 47874625832: ETXTBSY after the retry budget

2026-12-08. The Linux PTS job on `aab6ef91c` failed `TestJustWrittenCompilerRunsUnderForkLoad`:

```
exec_test.go:36: compilerVersion: cannot run the C compiler "/tmp/TestJustWrittenCompilerRunsUnderForkLoad4033046415/001/cc" (install clang or set PTS_CC): fork/exec /tmp/TestJustWrittenCompilerRunsUnderForkLoad4033046415/001/cc: text file busy
```

All 16 one-millisecond retries hit ETXTBSY. Later runs on 9f3382b8c through f73de6be4 passed that job. The flake did not reproduce here in 60 runs on two CPUs, 30 with six busy hogs, or 10 pinned to one CPU with 16 hogs.

## RED

A second write descriptor that closes 100 ms late stands in for an unscheduled fork (`TestJustWrittenCompilerRunsOnceALateWriterCloses`, `pts/toolchain/exec_linux_test.go`). Final test files, `toolchain.go` from `aab6ef91c` through `go test -overlay`, with a scratch `execToolBusyBudget` constant so the file compiles:

```
$ go test -overlay <old toolchain.go from aab6ef91c + scratch execToolBusyBudget> -count=3 -run 'TestJustWrittenCompilerRunsOnceALateWriterCloses' ./pts/toolchain/
--- FAIL: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.10s)
    exec_linux_test.go:32: run while a writer closes 100ms late: /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses1978962746/001/cc --version: fork/exec /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses1978962746/001/cc: text file busy
--- FAIL: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.10s)
    exec_linux_test.go:32: run while a writer closes 100ms late: /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses2631097453/001/cc --version: fork/exec /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses2631097453/001/cc: text file busy
--- FAIL: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.10s)
    exec_linux_test.go:32: run while a writer closes 100ms late: /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses2668060519/001/cc --version: fork/exec /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses2668060519/001/cc: text file busy
FAIL
FAIL	github.com/microsoft/typescript-go/pts/toolchain	0.310s
FAIL
exit=1
```

## GREEN

`execTool` retries for a two-second budget from the first ETXTBSY, waits doubling from 1 ms to 64 ms. `TestCompilerThatStaysBusyFailsWithTextFileBusy` checks that a binary a writer keeps open still fails with ETXTBSY, and not before the budget:

```
$ go test -count=3 -v -run 'TestJustWrittenCompiler|TestCompilerThatStaysBusy' ./pts/toolchain/
--- PASS: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.14s)
--- PASS: TestJustWrittenCompilerRunsUnderForkLoad (0.69s)
--- PASS: TestCompilerThatStaysBusyFailsWithTextFileBusy (2.02s)
--- PASS: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.14s)
--- PASS: TestJustWrittenCompilerRunsUnderForkLoad (0.78s)
--- PASS: TestCompilerThatStaysBusyFailsWithTextFileBusy (2.03s)
--- PASS: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.13s)
--- PASS: TestJustWrittenCompilerRunsUnderForkLoad (0.83s)
--- PASS: TestCompilerThatStaysBusyFailsWithTextFileBusy (2.01s)
PASS
ok  	github.com/microsoft/typescript-go/pts/toolchain	8.771s
exit=0
```

`GOMAXPROCS=4 go test -count=1 ./pts/toolchain/`: `ok` (10.0 s).

## Review

`8a28efadb` was NOT READY (named `reviewer`, claude-opus-5-5). One blocker: macOS never refuses to exec a file that is open for writing (XNU's `v_writecount` → ETXTBSY check in `exec_check_permissions` is under `#if 0`), so the stays-busy test would fail on the macOS job, which runs `make test`. That job is cancelled with no steps at the moment (`macos-14-arm64-us-default` not supported), so CI was still green. Nits: the RED transcript's line number was from an earlier draft of the test; the stays-busy test added a fixed 2 s; the budget comment described the old code. The reviewer reproduced RED on the old code (3 of 3) and GREEN on the new (18 passes, 2 runs under `taskset -c 0,1`), and checked cancellation (50 ms deadline returned after 50.6 ms), output (20 runs printed exactly `recording tool`), the error shape, and that production code never writes an executable.

The follow-up moves both busy tests to `exec_linux_test.go`, runs the stays-busy test in parallel, regenerates RED above with the final test files, and rewords the comment. `GOOS=darwin go vet ./pts/toolchain/` is clean.
