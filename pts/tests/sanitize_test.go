package tests

import (
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

// sanitizerOptions are the AddressSanitizer options programs run with: the loops live as
// long as the process, and the collector scans real stacks.
const sanitizerOptions = "ASAN_OPTIONS=detect_leaks=0:detect_stack_use_after_return=0"

// sanitizeSample are run programs whose generated C and runtime calls the sanitize profile
// (AddressSanitizer and UndefinedBehaviorSanitizer) once reported, or that cover what it
// reported: accessors called through a function pointer of another type (C60, C397) and
// offsets of null pointers. PTS_BUILD_PROFILE=sanitize runs every program of the suite
// under it instead, as the nightly workflow does.
var sanitizeSample = []string{
	"accessors_dynamic", "accessors_dynamic_integers", "fetch_init_undeclared_members", "generic_instanceof_nongeneric_source",
	"iterator_close_order", "json_parse", "request_init_element_headers", "thenables",
}

// TestProgramsUnderSanitizers runs sanitizeSample under the sanitizers: none may report
// anything, and each must print what it prints without them.
func TestProgramsUnderSanitizers(t *testing.T) {
	t.Parallel()
	for _, name := range sanitizeSample {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path, err := filepath.Abs(filepath.Join("run", name+".pts"))
			assert.NilError(t, err)
			spec := ensureSpec(t, path)
			exe := buildSanitized(t, path)
			got := execute(t, filepath.Dir(path), []string{sanitizerOptions}, exe)
			assert.Assert(t, !strings.Contains(got.stderr, "Sanitizer") && !strings.Contains(got.stderr, "runtime error:"), "stderr:\n%s", got.stderr)
			want := expectedRun(t, spec, path, nil)
			assert.Equal(t, got.stdout, want.stdout)
			assert.Equal(t, got.exitCode, want.exitCode, "stderr:\n%s", got.stderr)
		})
	}
}
