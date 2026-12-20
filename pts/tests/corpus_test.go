package tests

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/typescript-go/pts/diagnostic"
	"github.com/microsoft/typescript-go/pts/driver"
	"gotest.tools/v3/assert"
)

// skipCategories are the kinds of cause a skipped corpus program's `// skip:` line starts
// with (M6.0b5): a documented difference from Node (SPEC §8), a feature that isn't built
// yet (PTS1001), or a bug, which the corpus report counts as intentional differences,
// unsupported and failing.
var skipCategories = []string{"by design", "unsupported", "bug"}

// skipCategory is the category a corpus program's skip cause starts with (`by design:
// D-038: …`), or "" if it starts with none.
func skipCategory(skip string) string {
	category, _, ok := strings.Cut(skip, ": ")
	if !ok || !slices.Contains(skipCategories, category) {
		return ""
	}
	return category
}

// TestCorpusMatchesNode runs every program of the corpus of realistic programs,
// corpus/<theme>/*.pts (M3.7), and holds it to its classification (H18). Each is plain
// TypeScript. One without a `// skip:` line must print what Node prints and exit as Node
// does; a skipped one must still behave as its category says (assertCorpusProgram). The
// counts it logs are what these runs showed.
func TestCorpusMatchesNode(t *testing.T) {
	t.Parallel()
	node := findNode(t)
	var report corpusReport
	t.Cleanup(func() { t.Log(report.String()) })
	for _, path := range testFiles(t, filepath.Join("corpus", "*")) {
		t.Run(filepath.Base(filepath.Dir(path))+"/"+testName(path), func(t *testing.T) {
			t.Parallel()
			var category string
			t.Cleanup(func() { report.add(t, category) })
			category = assertCorpusProgram(t, node, path)
		})
	}
}

// TestCorpusSkipsAreClassified requires every skipped corpus program's cause to start
// with its category, and logs the inventory those labels give (`corpus/report.sh` lists
// the programs); TestCorpusMatchesNode runs each program against its label.
func TestCorpusSkipsAreClassified(t *testing.T) {
	t.Parallel()
	paths := testFiles(t, filepath.Join("corpus", "*"))
	counts := map[string]int{}
	for _, path := range paths {
		spec, err := readSpec(path)
		assert.NilError(t, err, "malformed test directives in %s", path)
		if spec.skip == "" {
			continue
		}
		category := skipCategory(spec.skip)
		if category == "" {
			t.Errorf("%s: the cause of a corpus skip starts with one of %q and a colon: %q", path, skipCategories, spec.skip)
		}
		counts[category]++
	}
	skipped := counts["by design"] + counts["unsupported"] + counts["bug"] + counts[""]
	t.Logf("corpus inventory (skip lines): %d programs: %d classified compatible, %d intentional differences, %d unsupported, %d failing",
		len(paths), len(paths)-skipped, counts["by design"], counts["unsupported"], counts["bug"])
}

// assertCorpusProgram checks the corpus program at path against its classification and
// returns its category: "" for a program that prints what Node prints.
func assertCorpusProgram(t *testing.T, node string, path string) string {
	t.Helper()
	spec, err := readSpec(path)
	assert.NilError(t, err, "malformed test directives")
	modules, err := testModules(path)
	assert.NilError(t, err)
	features, err := programFeatures(filepath.Base(path), modules)
	assert.NilError(t, err)
	if len(features) > 0 {
		t.Fatalf("a corpus program is plain TypeScript (docs/SPEC.md §1.1), so that Node decides what it prints; this one uses ParallelScript features:\n%s", strings.Join(features, "\n"))
	}
	assert.Equal(t, spec.noDiff, "", "a corpus program is compared with Node; a difference is classified with a // skip: line")
	assert.Assert(t, len(spec.threads) == 0 && spec.publication == "", "a corpus program runs once, as Node runs it; remove its // threads: or // publication: line")
	category := skipCategory(spec.skip)
	pinsRun := spec.stdout != nil || spec.exitCode != 0 || len(spec.stderr) > 0
	switch {
	case spec.skip == "":
		assert.Assert(t, !pinsRun && len(spec.errors) == 0,
			"a corpus program compared with Node expects nothing of its own; remove what its classification left (.out, // expect:, // exit:, // stderr:, // error:)")
		assertSameAsNode(t, node, path, modules)
	case category == "by design":
		assert.Assert(t, len(spec.errors) == 0, "an intentional difference compiles; remove its // error: lines")
		assertDocumentedDifference(t, node, path, spec, modules)
	case category == "unsupported":
		assert.Assert(t, !pinsRun, "an unsupported program doesn't compile, so it pins no run; remove its .out, // expect:, // exit: and // stderr: lines")
		assertNotSupportedYet(t, path, spec)
	case category == "bug":
		assert.Assert(t, !pinsRun && len(spec.errors) == 0, "a known bug is held only to differing from Node; remove what it expects (.out, // expect:, // exit:, // stderr:, // error:)")
		assertKnownBug(t, node, path, modules)
	default:
		t.Fatalf("the cause of a corpus skip starts with one of %q and a colon: %q", skipCategories, spec.skip)
	}
	return category
}

// assertDocumentedDifference checks an intentional difference from Node (`by design`): the
// program prints what its spec pins, which isn't what Node prints.
func assertDocumentedDifference(t *testing.T, node string, path string, spec testSpec, modules map[string]string) {
	t.Helper()
	assert.Assert(t, spec.stdout != nil, "an intentional difference pins what pts prints, in a .out file or an // expect: block")
	got := runPts(t, path)
	assertNoCrashOrHang(t, got)
	assertRunAsExpected(t, spec, got)
	want := runNode(t, node, modules, filepath.Base(path))
	assert.Assert(t, got.stdout != want.stdout || got.exitCode != want.exitCode,
		"prints what Node prints and exits as Node does now: remove its // skip: line and what it expects (corpus/unskip.sh)")
}

// assertNotSupportedYet checks a program that uses a feature not built yet (`unsupported`):
// it fails to compile with a PTS1001 error, its errors contain its `// error:` texts, and
// none is an internal compiler error.
func assertNotSupportedYet(t *testing.T, path string, spec testSpec) {
	t.Helper()
	assert.Assert(t, len(spec.errors) > 0, "an unsupported program names the PTS1001 error it stops at in an // error: line")
	_, err := driver.EmitC(t.Context(), path)
	assert.Assert(t, err != nil, "compiles now: compare it with Node (corpus/compare.sh) and classify it again")
	diagnostics := assertCompileErrors(t, path, err)
	report := formatDiagnostics(diagnostics, filepath.Dir(path))
	assert.Assert(t, slices.ContainsFunc(diagnostics, func(d diagnostic.Diagnostic) bool { return d.Code == diagnostic.NotSupportedYet }),
		"no %s error:\n%s", diagnostic.NotSupportedYet, report)
	for _, want := range spec.errors {
		assert.Assert(t, strings.Contains(report, want), "no error contains %q; errors:\n%s", want, report)
	}
}

// assertCompileErrors requires err, a failed build of the program at path, to be errors in
// the program, and returns them: a failure of the compiler (an internal compiler error,
// PTS9001: a panic or C that the C compiler rejects) is never classified away.
func assertCompileErrors(t *testing.T, path string, err error) []diagnostic.Diagnostic {
	t.Helper()
	var internal *diagnostic.InternalError
	assert.Assert(t, !errors.As(err, &internal), "an internal compiler error:\n%v", err)
	var compileErr *diagnostic.Error
	assert.Assert(t, errors.As(err, &compileErr), "fails without compile errors: %v", err)
	assert.Assert(t, !slices.ContainsFunc(compileErr.Diagnostics, func(d diagnostic.Diagnostic) bool { return d.Code == diagnostic.Internal }),
		"an internal compiler error:\n%s", formatDiagnostics(compileErr.Diagnostics, filepath.Dir(path)))
	return compileErr.Diagnostics
}

// assertKnownBug checks a program a known bug breaks (`bug`): it still doesn't compile, or
// doesn't print what Node prints or exit as Node does. The log says which. An internal
// compiler error, a crash or a hang is never classified away.
func assertKnownBug(t *testing.T, node string, path string, modules map[string]string) {
	t.Helper()
	exe, err := buildProgram(path)
	if err != nil {
		diagnostics := assertCompileErrors(t, path, err)
		t.Logf("fails to compile:\n%s", formatDiagnostics(diagnostics, filepath.Dir(path)))
		return
	}
	got := execute(t, filepath.Dir(path), nil, exe)
	assertNoCrashOrHang(t, got)
	want := runNode(t, node, modules, filepath.Base(path))
	assert.Assert(t, got.stdout != want.stdout || got.exitCode != want.exitCode, "prints what Node prints and exits as Node does now: remove its // skip: line")
	t.Logf("differs from Node: exit code %d (Node %d), stdout the same: %t", got.exitCode, want.exitCode, got.stdout == want.stdout)
}

// assertNoCrashOrHang requires a classified program's run to have ended by itself, without
// a crash: not killed by a signal or by execute's timeout (a hang), and not stopped by an
// internal compiler error the runtime reports (pts_unreachable).
func assertNoCrashOrHang(t *testing.T, got runResult) {
	t.Helper()
	assert.Assert(t, got.exitCode >= 0, "killed by a signal or the timeout; stderr:\n%s", got.stderr)
	assert.Assert(t, !strings.Contains(got.stderr, "internal compiler error"), "an internal compiler error at run time:\n%s", got.stderr)
}

// corpusReport counts TestCorpusMatchesNode's programs by category, as their runs showed. No
// program's test skips today; one that did would be counted as skipped, never as passing
// its category's checks.
type corpusReport struct {
	mu      sync.Mutex
	counts  map[string]int
	failed  int
	skipped int
}

// add counts a program of the given category once its test is over: as the category if
// its checks passed.
func (r *corpusReport) add(t *testing.T, category string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case t.Failed():
		r.failed++
	case t.Skipped():
		r.skipped++
	default:
		if r.counts == nil {
			r.counts = map[string]int{}
		}
		r.counts[category]++
	}
}

func (r *corpusReport) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := r.failed + r.skipped
	for _, count := range r.counts {
		total += count
	}
	return fmt.Sprintf("corpus, as run: %d programs: %d Node-identical, %d intentional differences, %d unsupported, %d failing; %d failed their checks, %d skipped",
		total, r.counts[""], r.counts["by design"], r.counts["unsupported"], r.counts["bug"], r.failed, r.skipped)
}
