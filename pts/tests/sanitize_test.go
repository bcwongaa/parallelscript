package tests

import (
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

// sanitizeSample are run programs whose generated C and runtime calls the sanitize profile
// (AddressSanitizer and UndefinedBehaviorSanitizer) once reported, or that cover what it
// reported: accessors called through a function pointer of another type (C60, C397), offsets
// and copies of null pointers. PTS_BUILD_PROFILE=sanitize runs every program of the suite
// under it instead, as the nightly workflow does.
var sanitizeSample = []string{
	"accessors_dynamic", "accessors_dynamic_integers", "any_views", "fetch_init_undeclared_members",
	"generic_any_instance_object_operations", "generic_instanceof_nongeneric_source", "iterator_close_order", "json_parse",
	"request_init_element_headers", "stack_frames", "stack_frames_of_failed_checks", "thenables",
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
			got := execute(t, filepath.Dir(path), nil, exe)
			assert.Assert(t, !strings.Contains(got.stderr, "Sanitizer") && !strings.Contains(got.stderr, "runtime error:"), "stderr:\n%s", got.stderr)
			want := expectedRun(t, spec, path, nil)
			assert.Equal(t, got.stdout, want.stdout)
			assert.Equal(t, got.exitCode, want.exitCode, "stderr:\n%s", got.stderr)
		})
	}
}
