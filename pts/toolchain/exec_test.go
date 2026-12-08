package toolchain

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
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
