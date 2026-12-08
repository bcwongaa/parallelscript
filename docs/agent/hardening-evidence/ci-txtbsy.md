# CI run 47874625832: ETXTBSY after the retry budget

2026-12-08. The Linux PTS job on `aab6ef91c` failed `TestJustWrittenCompilerRunsUnderForkLoad`:

```
exec_test.go:36: compilerVersion: cannot run the C compiler "/tmp/TestJustWrittenCompilerRunsUnderForkLoad4033046415/001/cc" (install clang or set PTS_CC): fork/exec /tmp/TestJustWrittenCompilerRunsUnderForkLoad4033046415/001/cc: text file busy
```

All 16 one-millisecond retries hit ETXTBSY. Later runs on 9f3382b8c through f73de6be4 passed that job. The flake did not reproduce here in 60 runs on two CPUs, 30 with six busy hogs, or 10 pinned to one CPU with 16 hogs.

## RED

A second write descriptor that closes 100 ms late stands in for an unscheduled fork. Test added, `execTool` unchanged:

```
$ git rev-parse HEAD
82ad0e466e36c34d50d3830024c208d4c60b2eb8
$ go test -count=3 -run TestJustWrittenCompilerRunsOnceALateWriterCloses ./pts/toolchain/  (test added, execTool unchanged)
--- FAIL: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.10s)
    exec_test.go:68: run while a writer closes 100ms late: /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses265128992/001/cc --version: fork/exec /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses265128992/001/cc: text file busy
--- FAIL: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.10s)
    exec_test.go:68: run while a writer closes 100ms late: /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses2583630409/001/cc --version: fork/exec /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses2583630409/001/cc: text file busy
--- FAIL: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.10s)
    exec_test.go:68: run while a writer closes 100ms late: /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses2954357846/001/cc --version: fork/exec /tmp/TestJustWrittenCompilerRunsOnceALateWriterCloses2954357846/001/cc: text file busy
FAIL
FAIL	github.com/microsoft/typescript-go/pts/toolchain	0.310s
FAIL
exit=1
```

## GREEN

`execTool` retries for a two-second budget, waits doubling from 1 ms to 64 ms:

```
$ go test -count=3 -v -run 'TestJustWrittenCompiler|TestCompilerThatStaysBusy' ./pts/toolchain/  (fix applied)
=== RUN   TestJustWrittenCompilerRunsUnderForkLoad
--- PASS: TestJustWrittenCompilerRunsUnderForkLoad (1.08s)
=== RUN   TestJustWrittenCompilerRunsOnceALateWriterCloses
--- PASS: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.14s)
=== RUN   TestCompilerThatStaysBusyFailsWithTextFileBusy
--- PASS: TestCompilerThatStaysBusyFailsWithTextFileBusy (2.02s)
=== RUN   TestJustWrittenCompilerRunsUnderForkLoad
--- PASS: TestJustWrittenCompilerRunsUnderForkLoad (1.12s)
=== RUN   TestJustWrittenCompilerRunsOnceALateWriterCloses
--- PASS: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.14s)
=== RUN   TestCompilerThatStaysBusyFailsWithTextFileBusy
--- PASS: TestCompilerThatStaysBusyFailsWithTextFileBusy (2.01s)
=== RUN   TestJustWrittenCompilerRunsUnderForkLoad
--- PASS: TestJustWrittenCompilerRunsUnderForkLoad (0.89s)
=== RUN   TestJustWrittenCompilerRunsOnceALateWriterCloses
--- PASS: TestJustWrittenCompilerRunsOnceALateWriterCloses (0.13s)
=== RUN   TestCompilerThatStaysBusyFailsWithTextFileBusy
--- PASS: TestCompilerThatStaysBusyFailsWithTextFileBusy (2.02s)
PASS
ok  	github.com/microsoft/typescript-go/pts/toolchain	9.550s
exit=0
```

`GOMAXPROCS=4 go test -count=1 ./pts/toolchain/`: `ok` (19.7 s).
