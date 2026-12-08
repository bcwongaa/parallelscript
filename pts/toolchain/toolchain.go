package toolchain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"
)

// cacheFormat changes whenever the layout or meaning of cache entries changes.
const cacheFormat = "pts-toolchain-1"

const maxParallelCompiles = 6

// Profile selects how the runtime and the program are compiled.
type Profile int

const (
	// Release is the normal build: clang -O2.
	Release Profile = iota
	// Sanitize builds the runtime and program with AddressSanitizer and UndefinedBehaviorSanitizer.
	Sanitize
	// ThreadSanitize builds them with ThreadSanitizer. Programs must not collect on several
	// threads (run them with GC_DONT_GC=1): bdwgc stops the world with signals, which fail
	// under TSan (D-122).
	ThreadSanitize
	// PublicationCheck builds them with the publication checker (H35b,
	// pts/runtime/src/publication_check.c): clang reports every store to it, and the link
	// sends the runtime's allocations through it, so a program ends with a report where a
	// thread makes a new object reachable by other threads before a store-store barrier.
	PublicationCheck
)

func (p Profile) String() string {
	switch p {
	case Sanitize:
		return "sanitize"
	case ThreadSanitize:
		return "tsan"
	case PublicationCheck:
		return "publication"
	}
	return "release"
}

// BuildProfileVar names the profile that builds of programs (pts build, pts run, the tests'
// builds) use instead of Release, so that a whole test run goes through a checker:
// PTS_BUILD_PROFILE=publication runs every program under the publication checker.
const BuildProfileVar = "PTS_BUILD_PROFILE"

// BuildProfile is the profile that $PTS_BUILD_PROFILE names, Release if it is unset.
func BuildProfile() (Profile, error) {
	name := os.Getenv(BuildProfileVar)
	for _, p := range []Profile{Release, Sanitize, ThreadSanitize, PublicationCheck} {
		if name == "" || name == p.String() {
			return p, nil
		}
	}
	return Release, fmt.Errorf("%s: unknown profile %q: pts builds with release, sanitize, tsan or publication", BuildProfileVar, name)
}

// flags compile the runtime and programs. -ffp-contract=off keeps clang from fusing
// a*b+c into one FMA, which JS's step-by-step rounding forbids; -fno-math-errno lets
// clang inline sqrt and friends, since nothing reads errno after them;
// -falign-functions=32 starts functions on 32-byte boundaries, as Go's linker does, so
// a hot function's speed doesn't depend on where the linker happens to put it (D-119).
func (p Profile) flags() []string {
	switch p {
	case Sanitize:
		return []string{"-O1", "-g", "-ffp-contract=off", "-fno-math-errno", "-fno-omit-frame-pointer", "-fsanitize=address,undefined", "-fno-sanitize-recover=undefined"}
	case ThreadSanitize:
		return []string{"-O1", "-g", "-ffp-contract=off", "-fno-math-errno", "-fno-omit-frame-pointer", "-fsanitize=thread"}
	case PublicationCheck:
		// clang 18 calls __sanitizer_cov_store<N> for trace-stores only with a coverage
		// type such as func, which adds no callbacks of its own. Without memset and memcpy
		// as builtins, clang doesn't merge a literal's stores of zeros or copies into one
		// that the checker can't see, which would make a later store look like a fill.
		return []string{"-O1", "-g", "-ffp-contract=off", "-fno-math-errno", "-fno-omit-frame-pointer", "-fno-builtin-memset", "-fno-builtin-memcpy",
			"-fsanitize-coverage=func,trace-stores", "-DPTS_PUBLICATION_CHECK"}
	}
	return []string{"-O2", "-g", "-ffp-contract=off", "-fno-math-errno", "-falign-functions=32"}
}

// publicationWraps are the functions the publication checker wraps: the bdwgc functions
// that the runtime allocates and frees with (GC_MALLOC, GC_MALLOC_ATOMIC, GC_GCJ_MALLOC,
// GC_MALLOC_UNCOLLECTABLE, GC_REALLOC and GC_FREE, without GC_DEBUG), and the pthread
// locks that order what the runtime publishes under them.
var publicationWraps = []string{
	"GC_malloc", "GC_malloc_atomic", "GC_gcj_malloc", "GC_malloc_uncollectable", "GC_realloc", "GC_free",
	"pthread_mutex_lock", "pthread_mutex_trylock", "pthread_mutex_unlock", "pthread_once",
}

// linkFlags link programs: for PublicationCheck, its wraps.
func (p Profile) linkFlags() []string {
	if p != PublicationCheck {
		return nil
	}
	flags := make([]string, len(publicationWraps))
	for i, name := range publicationWraps {
		flags[i] = "-Wl,--wrap=" + name
	}
	return flags
}

// Toolchain compiles C against the ParallelScript runtime.
type Toolchain struct {
	Home     string // contains pts/runtime and pts/third_party
	CacheDir string // built archives live in <CacheDir>/<name>-<key>/
	CC       string
	AR       string
	Target   Target // what executables run on: the zero Target for this machine
}

// New finds the PTS home and cache dir. $PTS_CC and $PTS_AR override clang and ar, and
// $PTS_TARGET this machine as the target.
func New() (*Toolchain, error) {
	return NewFor(Target{})
}

// NewFor is New for target, which wins over $PTS_TARGET unless it is the zero Target.
func NewFor(target Target) (*Toolchain, error) {
	home, err := FindHome()
	if err != nil {
		return nil, err
	}
	cacheDir, err := DefaultCacheDir()
	if err != nil {
		return nil, err
	}
	if target == (Target{}) {
		if target, err = targetFromEnv(); err != nil {
			return nil, err
		}
	}
	return &Toolchain{Home: home, CacheDir: cacheDir, CC: envOr("PTS_CC", "clang"), AR: envOr("PTS_AR", "ar"), Target: target}, nil
}

func envOr(name string, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// Runtime is a built runtime: what a C compiler needs to compile and link a program against it.
type Runtime struct {
	Profile     Profile
	IncludeDirs []string // absolute
	Archives    []string // absolute, in link order
}

// Runtime returns the runtime for the profile, building it and the vendored libraries
// into the cache first if needed. Concurrent callers, even in other processes, build each archive once.
func (t *Toolchain) Runtime(ctx context.Context, profile Profile) (*Runtime, error) {
	ccVersion, err := t.compilerVersion(ctx)
	if err != nil {
		return nil, err
	}
	if profile == PublicationCheck && t.darwin() {
		return nil, errors.New("the publication checker needs GNU ld's --wrap, so it builds for Linux only")
	}
	built := &Runtime{Profile: profile, IncludeDirs: t.absolute(runtimeLibrary.includes)}
	libuv, bdwgc, libbacktrace := libuvLibrary, bdwgcLibrary, libbacktraceLibrary
	if t.darwin() {
		libuv, bdwgc, libbacktrace = libuvDarwinLibrary, bdwgcDarwinLibrary, libbacktraceDarwinLibrary
	}
	builds := []struct {
		lib   library
		flags []string
	}{
		{runtimeLibrary, profile.flags()},
		{mbedtlsLibrary, vendoredFlags},
		{ryuLibrary, vendoredFlags},
		{pcre2Library, vendoredFlags},
		{libuv, vendoredFlags},
		{bdwgc, vendoredFlags},
		{libbacktrace, vendoredFlags},
	}
	for _, b := range builds {
		archive, err := t.ensureArchive(ctx, b.lib, slices.Concat(t.targetFlags(), b.flags), ccVersion)
		if err != nil {
			return nil, t.crossFailure(err)
		}
		built.Archives = append(built.Archives, archive)
	}
	return built, nil
}

// CompileProgram compiles C files and links them with the runtime into an executable.
func (t *Toolchain) CompileProgram(ctx context.Context, rt *Runtime, cFiles []string, output string) error {
	args := slices.Concat(t.targetFlags(), rt.Profile.flags(), []string{"-std=c11", "-o", output})
	for _, dir := range rt.IncludeDirs {
		args = append(args, "-I", dir)
	}
	args = slices.Concat(args, cFiles, rt.Archives, t.systemLibraries(), rt.Profile.linkFlags())
	return t.run(ctx, t.CC, args...)
}

// CheckProgram checks C files with the C compiler as CompileProgram compiles them for the
// profile, without compiling or linking them (-fsyntax-only): it rejects what the compiler
// rejects there. It needs only the runtime's headers, not its archives.
func (t *Toolchain) CheckProgram(ctx context.Context, profile Profile, cFiles []string) error {
	args := slices.Concat(t.targetFlags(), profile.flags(), []string{"-std=c11", "-fsyntax-only", "-w"})
	for _, dir := range t.absolute(runtimeLibrary.includes) {
		args = append(args, "-I", dir)
	}
	return t.run(ctx, t.CC, slices.Concat(args, cFiles)...)
}

func (t *Toolchain) absolute(paths []string) []string {
	result := make([]string, len(paths))
	for i, p := range paths {
		result[i] = filepath.Join(t.Home, p)
	}
	return result
}

func (t *Toolchain) compilerVersion(ctx context.Context) (string, error) {
	var out bytes.Buffer
	err := execTool(ctx, t.CC, []string{"--version"}, &out, io.Discard)
	if err != nil {
		return "", fmt.Errorf("cannot run the C compiler %q (install clang or set PTS_CC): %w", t.CC, err)
	}
	return out.String(), nil
}

// ensureArchive returns the path of lib<name>.a for this library and flags, building it if the cache lacks it.
func (t *Toolchain) ensureArchive(ctx context.Context, lib library, flags []string, ccVersion string) (string, error) {
	key, err := t.cacheKey(lib, flags, ccVersion)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(t.CacheDir, lib.name+"-"+key)
	archive := filepath.Join(dir, "lib"+lib.name+".a")
	if fileExists(archive) {
		return archive, nil
	}
	if err := os.MkdirAll(t.CacheDir, 0o755); err != nil {
		return "", err
	}
	unlock, err := lockFile(dir + ".lock")
	if err != nil {
		return "", err
	}
	defer unlock()
	if fileExists(archive) {
		return archive, nil // another process built it while we waited
	}
	if err := t.buildArchive(ctx, lib, flags, dir); err != nil {
		return "", fmt.Errorf("building %s: %w", lib.name, err)
	}
	return archive, nil
}

func (t *Toolchain) cacheKey(lib library, flags []string, ccVersion string) (string, error) {
	hash := sha256.New()
	fmt.Fprintf(hash, "%s\n%s\n%q\n%q\n%q\n%q\n%q\n%s\n", cacheFormat, lib.name, lib.sources, lib.glob, lib.includes, lib.defines, slices.Concat(lib.flags, flags), ccVersion)
	paths := slices.Clone(lib.keyFiles)
	for _, dir := range lib.keyDirs {
		files, err := listFiles(filepath.Join(t.Home, dir))
		if err != nil {
			return "", err
		}
		for _, f := range files {
			rel, _ := filepath.Rel(t.Home, f)
			paths = append(paths, rel)
		}
	}
	for _, p := range paths {
		content, err := os.ReadFile(filepath.Join(t.Home, p))
		if err != nil {
			return "", fmt.Errorf("hashing %s (are the submodules checked out? run `git submodule update --init pts/third_party`): %w", p, err)
		}
		fmt.Fprintf(hash, "%s %d\n", p, len(content))
		hash.Write(content)
	}
	return hex.EncodeToString(hash.Sum(nil))[:16], nil
}

func listFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, path)
		}
		return err
	})
	return files, err
}

// buildArchive compiles the library in a temporary dir and renames it to dir, so a dir that exists is always complete.
func (t *Toolchain) buildArchive(ctx context.Context, lib library, flags []string, dir string) error {
	sources, err := t.librarySources(lib)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(t.CacheDir, lib.name+"-tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	objects := make([]string, len(sources))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(min(runtime.NumCPU(), maxParallelCompiles))
	for i, source := range sources {
		objects[i] = filepath.Join(tmp, fmt.Sprintf("%03d-%s.o", i, strings.TrimSuffix(filepath.Base(source), ".c")))
		group.Go(func() error {
			return t.run(groupCtx, t.CC, t.compileArgs(lib, flags, source, objects[i])...)
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	if err := t.run(ctx, t.AR, slices.Concat([]string{"rcs", filepath.Join(tmp, "lib"+lib.name+".a")}, objects)...); err != nil {
		return err
	}
	for _, object := range objects {
		os.Remove(object)
	}
	return os.Rename(tmp, dir)
}

func (t *Toolchain) librarySources(lib library) ([]string, error) {
	root := filepath.Join(t.Home, lib.dir)
	if lib.glob == "" {
		sources := make([]string, len(lib.sources))
		for i, s := range lib.sources {
			sources[i] = filepath.Join(root, s)
		}
		return sources, nil
	}
	sources, err := filepath.Glob(filepath.Join(root, lib.glob))
	if err == nil && len(sources) == 0 {
		err = fmt.Errorf("no sources match %s", filepath.Join(root, lib.glob))
	}
	return sources, err
}

func (t *Toolchain) compileArgs(lib library, flags []string, source string, object string) []string {
	args := slices.Concat(flags, lib.flags)
	for _, dir := range lib.includes {
		args = append(args, "-I", filepath.Join(t.Home, dir))
	}
	for _, define := range lib.defines {
		args = append(args, "-D"+define)
	}
	return append(args, "-c", source, "-o", object)
}

// CommandError is a command of the toolchain that failed, with what it printed.
type CommandError struct {
	Command []string // the program and its arguments
	Err     error    // how it failed: its exit status, or why it didn't start
	Output  string   // its stdout and stderr, interleaved
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("%s: %v\n%s", strings.Join(e.Command, " "), e.Err, e.Output)
}

func (e *CommandError) Unwrap() error { return e.Err }

// execToolBusyBudget is how long a just-written executable may stay busy.
// ETXTBSY clears once the fork still holding the write descriptor reaches
// its own exec (https://go.dev/issue/22315). On a loaded machine that fork
// can stay unscheduled for longer than the 15 ms that 16 one-millisecond
// waits allowed (CI run 47874625832). A binary that stays busy still
// returns ETXTBSY once the budget is spent.
const execToolBusyBudget = 2 * time.Second

// A miss usually clears within a millisecond, so the waits between tries
// start there and double up to execToolMaxGap.
const (
	execToolFirstGap = time.Millisecond
	execToolMaxGap   = 64 * time.Millisecond
)

// execTool runs name. Writing an executable and running it at once can fail
// with ETXTBSY while a fork still holds the descriptor that wrote it
// (https://go.dev/issue/22315). That descriptor is CLOEXEC, so a later try
// succeeds once the fork reaches its own exec. A command that starts and
// then fails is not retried.
func execTool(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error {
	var giveUp time.Time
	gap := execToolFirstGap
	for {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		err := cmd.Run()
		if !errors.Is(err, syscall.ETXTBSY) {
			return err
		}
		if giveUp.IsZero() {
			giveUp = time.Now().Add(execToolBusyBudget)
		} else if time.Now().After(giveUp) {
			return err
		}
		timer := time.NewTimer(gap)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		gap = min(2*gap, execToolMaxGap)
	}
}

// run executes a command; on failure the error is a *CommandError.
func (t *Toolchain) run(ctx context.Context, name string, args ...string) error {
	var output bytes.Buffer
	if err := execTool(ctx, name, args, &output, &output); err != nil {
		return &CommandError{Command: append([]string{name}, args...), Err: err, Output: output.String()}
	}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// lockFile takes an exclusive advisory lock on path, creating it if needed.
func lockFile(path string) (unlock func(), err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return func() {
		unix.Flock(int(file.Fd()), unix.LOCK_UN)
		file.Close()
	}, nil
}
