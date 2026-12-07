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

	dir := t.TempDir()
	path := filepath.Join(dir, "cc")
	script := []byte("#!/bin/sh\necho recording tool\n")
	tc := &Toolchain{CC: path}
	for range 300 {
		if err := os.WriteFile(path, script, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := tc.compilerVersion(ctx); err != nil {
			t.Fatalf("compilerVersion: %v", err)
		}
		if err := tc.run(ctx, path, "--version"); err != nil {
			t.Fatalf("run: %v", err)
		}
	}
}
