package tests

import (
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

// A failed batch must still fail the program, with enough context to distinguish
// warm-up from measured requests and identify the original TLS error in CI.
func TestFetchHTTPSBatchFailureDiagnostics(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "fetch_tls_parallel")
	lab := startTLSLab(t)
	args := append([]string(nil), lab.args...)
	for i, arg := range args {
		if strings.HasPrefix(arg, "localhost=") {
			args[i] = "localhost=" + lab.base("untrusted")
		}
	}
	got := runTLSProgram(t, []string{"NODE_EXTRA_CA_CERTS=" + lab.trusted, "PTS_THREADS=4"}, exe, args...)
	assert.Equal(t, got.exitCode, 1, "%s%s", got.stdout, got.stderr)
	assert.Assert(t, strings.Contains(got.stderr, "fetchAll count=50 index="), "missing batch context:\n%s", got.stderr)
	assert.Assert(t, strings.Contains(got.stderr, "url="+lab.base("untrusted")+"/n/"), "missing request URL:\n%s", got.stderr)
	assert.Assert(t, strings.Contains(got.stderr, "TypeError: fetch failed | UNABLE_TO_VERIFY_LEAF_SIGNATURE | cause=unable to verify the first certificate"), "missing original cause:\n%s", got.stderr)
	assert.Assert(t, strings.Contains(got.stderr, "Uncaught TypeError: fetch failed"), "original rejection was not propagated:\n%s", got.stderr)
}
