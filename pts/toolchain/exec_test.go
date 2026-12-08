package toolchain

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// A compiler written and then run, while other processes are forking, can fail
// once with ETXTBSY: a fork still holds the descriptor that wrote it
// (https://go.dev/issue/22315). The full suite hit that on
// TestMacOSAndLinuxUseSeparateArchivesWithTheSameCompiler.
func TestJustWrittenCompilerRunsUnderForkLoad(t *testing.T) {
	ctx := t.Context()
	var stop atomic.Bool
	defer stop.Store(true)
	for range 4 {
		go func() {
			for !stop.Load() {
				_ = exec.Command("/bin/true").Run()
			}
		}()
	}

	path := filepath.Join(t.TempDir(), "cc")
	tc := &Toolchain{CC: path}
	for range 300 {
		writeRecordingTool(t, path)
		if _, err := tc.compilerVersion(ctx); err != nil {
			t.Fatalf("compilerVersion: %v", err)
		}
		if err := tc.run(ctx, path, "--version"); err != nil {
			t.Fatalf("run: %v", err)
		}
	}
}

// The fork that holds the write descriptor can stay unscheduled for longer
// than a few milliseconds on a loaded machine; CI run 47874625832 failed
// TestJustWrittenCompilerRunsUnderForkLoad after 16 one-millisecond waits.
// A second descriptor that closes 100 ms late stands in for that fork.
func TestJustWrittenCompilerRunsOnceALateWriterCloses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cc")
	writeRecordingTool(t, path)
	lateWriter := openForWriting(t, path)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		time.Sleep(lateWriterHold)
		lateWriter.Close()
	}()
	defer func() { <-closed }()

	tc := &Toolchain{CC: path}
	if err := tc.run(t.Context(), path, "--version"); err != nil {
		t.Fatalf("run while a writer closes %v late: %v", lateWriterHold, err)
	}
}

// lateWriterHold is how long the stand-in fork keeps the write descriptor.
const lateWriterHold = 100 * time.Millisecond

// A binary that a writer keeps open is not that race, and still fails.
func TestCompilerThatStaysBusyFailsWithTextFileBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cc")
	writeRecordingTool(t, path)
	writer := openForWriting(t, path)
	defer writer.Close()

	tc := &Toolchain{CC: path}
	start := time.Now()
	err := tc.run(t.Context(), path, "--version")
	if !errors.Is(err, syscall.ETXTBSY) {
		t.Fatalf("run of a binary held open for writing: got %v, want ETXTBSY", err)
	}
	if elapsed := time.Since(start); elapsed < execToolBusyBudget {
		t.Fatalf("gave up after %v, before the %v budget", elapsed, execToolBusyBudget)
	}
}

// writeRecordingTool writes a stand-in compiler that only prints.
func writeRecordingTool(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho recording tool\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func openForWriting(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	return file
}
