package tests

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	// exprFuzzCases is the CI budget for each part: one program, the suite's program
	// timeout. PTS_FUZZ_CASES may raise it locally, up to exprFuzzCasesMax; CI leaves
	// it unset, so CI runs this count and the default seeds only.
	exprFuzzCases    = 48
	exprFuzzCasesMax = 400
)

// exprFuzzParts are the fixed seeds. concat holds classes with valueOf as the class,
// as any, as a union and as an interface, plus object literals; arithmetic holds
// plain number and boolean expressions.
var exprFuzzParts = []struct {
	name string
	seed uint64
	kind string
}{
	{"concat", 19, "concat"},
	{"arithmetic", 23, "arithmetic"},
}

// exprDecls are the types a generated line may name, in an order that compiles
// (a subclass after its parent).
var exprDecls = []struct {
	name   string
	source string
}{
	{"V", `class V {
  constructor(public n: number) {}
  valueOf(): number { return this.n; }
  toString(): string { return "T"; }
}`},
	{"Child", `class Child extends V {
  constructor(k: number) { super(k); }
}`},
	{"FieldParent", `class FieldParent {
  constructor(public n: number) {}
  valueOf: () => number = () => this.n;
  toString(): string { return "P"; }
}`},
	{"FieldChild", `class FieldChild extends FieldParent {
  constructor() { super(3); }
}`},
	{"OnlyToString", `class OnlyToString {
  toString(): string { return "S"; }
}`},
	{"StrVal", `class StrVal {
  valueOf(): string { return "sv"; }
  toString(): string { return "T"; }
}`},
	{"NonPrim", `class NonPrim {
  valueOf(): object { return {}; }
  toString(): string { return "np"; }
}`},
	{"HasVal", `interface HasVal {
  valueOf(): number;
}`},
}

// exprLine is one console.log and the declarations it needs.
type exprLine struct {
	code  string
	needs []string
}

// exprHolder is a value a string-result + may take. expr is source; it may contain
// one %d, filled with a small integer.
type exprHolder struct {
	expr  string
	needs []string
}

var exprHolders = []exprHolder{
	{"new V(%d)", []string{"V"}},
	{"(new V(%d) as any)", []string{"V"}},
	{"(new V(%d) as V | null)", []string{"V"}},
	{"(new V(%d) as HasVal)", []string{"V", "HasVal"}},
	{`({ valueOf(): number { return %d; }, toString(): string { return "L"; } })`, nil},
	{`({ valueOf: () => %d, toString: () => "F" })`, nil},
	{"new OnlyToString()", []string{"OnlyToString"}},
	{"(new OnlyToString() as any)", []string{"OnlyToString"}},
	{"(new StrVal() as any)", []string{"StrVal"}},
	{"%d", nil},
	{`"q"`, nil},
}

// TestGeneratedExpressionsMatchNode compares seeded typed expressions with Node (H19a).
// A difference is shrunk to the smallest of those lines that still differs. A crash, a
// hang or a compiler error fails; it is not a match. PTS_FUZZ_STORE, if set to a
// directory, receives the shrunk program.
func TestGeneratedExpressionsMatchNode(t *testing.T) {
	t.Parallel()
	node := findNode(t)
	count := exprFuzzCount()
	for _, part := range exprFuzzParts {
		t.Run(part.name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(part.seed, 11))
			var lines []exprLine
			if part.kind == "concat" {
				lines = concatLines(rng, count)
			} else {
				lines = arithmeticLines(rng, count)
			}
			source := exprProgram(lines)
			got, want := runExpr(t, node, source)
			if got.exitCode < 0 || want.exitCode < 0 {
				t.Fatalf("killed by a signal or the timeout (pts %d, node %d); not a match\npts stderr:\n%s\n%s", got.exitCode, want.exitCode, got.stderr, source)
			}
			if got.exitCode == want.exitCode && got.stdout == want.stdout {
				return
			}
			shrunk, shrunkGot, shrunkWant := shrinkExpr(t, node, lines, got, want)
			storeFuzzDivergence(t, shrunk)
			t.Fatalf("differs from Node\n--- program\n%s--- pts exit %d\n%s\n--- node exit %d\n%s\n--- pts stderr\n%s\n--- node stderr\n%s",
				shrunk, shrunkGot.exitCode, shrunkGot.stdout, shrunkWant.exitCode, shrunkWant.stdout, shrunkGot.stderr, shrunkWant.stderr)
		})
	}
}

// exprFuzzCount is the case count for this run: the default, unless PTS_FUZZ_CASES
// sets a larger one within the cap.
func exprFuzzCount() int {
	text := os.Getenv("PTS_FUZZ_CASES")
	if text == "" {
		return exprFuzzCases
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < exprFuzzCases || n > exprFuzzCasesMax {
		return exprFuzzCases
	}
	return n
}

// concatLines emits count expressions. The first lines always cover a null union, a
// non-primitive valueOf, an inherited valueOf, a string|V and a string|number; the
// rest walk every holder through string +, the reverse, and +=. Two of the fixed
// lines are a subclass whose valueOf is an inherited function field.
func concatLines(rng *rand.Rand, count int) []exprLine {
	lines := []exprLine{
		{`console.log("z" + (null as V | null));`, []string{"V"}},
		{`{ const o: any = new NonPrim(); console.log("o" + o); }`, []string{"NonPrim"}},
		{`console.log("c" + new Child(8));`, []string{"V", "Child"}},
		{`{ const c: any = new Child(8); console.log("d" + c); }`, []string{"V", "Child"}},
		{`console.log("f" + new FieldChild(), new FieldChild() + "f");`, []string{"FieldParent", "FieldChild"}},
		{`{ let s = "s"; s += new FieldChild(); console.log(s); }`, []string{"FieldParent", "FieldChild"}},
		{`{ const u: string | V = new V(4); console.log("x" + u, u + "y"); }`, []string{"V"}},
		{`{ const u: string | number = 3; console.log("n" + u); }`, nil},
		{`{ const u: string | number = "q"; console.log(u + "r"); }`, nil},
		{`{ const a: any = new V(2); const b: any = new V(3); console.log(a + b, typeof (a + b)); }`, []string{"V"}},
	}
	if count < len(lines) {
		return lines[:count]
	}
	forms := 4
	for i := 0; len(lines) < count; i++ {
		holder := exprHolders[i%len(exprHolders)]
		n := rng.IntN(21) - 10
		expr := holder.expr
		if strings.Contains(expr, "%") {
			expr = fmt.Sprintf(expr, n)
		}
		var code string
		switch (i / len(exprHolders)) % forms {
		case 0:
			code = fmt.Sprintf("console.log(\"p\" + %s, typeof (\"p\" + %s));", expr, expr)
		case 1:
			code = fmt.Sprintf("console.log(%s + \"p\");", expr)
		case 2:
			code = fmt.Sprintf("{ let s = \"s\"; s += %s; console.log(s); }", expr)
		default:
			code = fmt.Sprintf("{ let u: string | number = \"u\"; u += %s; console.log(u); }", expr)
		}
		lines = append(lines, exprLine{code, holder.needs})
	}
	return lines
}

// arithmeticLines emits count blocks of number and boolean operators on small integers.
func arithmeticLines(rng *rand.Rand, count int) []exprLine {
	lines := make([]exprLine, 0, count)
	for len(lines) < count {
		a, b := rng.IntN(41)-20, rng.IntN(41)-20
		switch rng.IntN(3) {
		case 0:
			lines = append(lines, exprLine{fmt.Sprintf(
				"{ let a = %d; let b = %d; console.log(a + b, a - b, a * b, a < b, a <= b, a > b, a >= b, a === b, a !== b, a == b, -a, +b, !a, !b); }",
				a, b), nil})
		case 1:
			lines = append(lines, exprLine{fmt.Sprintf("{ let a = %d; a += %d; console.log(a); }", a, b), nil})
		default:
			left, right := "true", "false"
			if rng.IntN(2) == 0 {
				left = "false"
			}
			if rng.IntN(2) == 0 {
				right = "true"
			}
			lines = append(lines, exprLine{fmt.Sprintf(
				"{ const f = (a: boolean, b: boolean) => console.log(a && b, a || b, !a, a ? 1 : 0, a === b); f(%s, %s); }",
				left, right), nil})
		}
	}
	return lines
}

// exprProgram is lines, preceded by the declarations they name, in exprDecls order.
func exprProgram(lines []exprLine) string {
	needed := map[string]bool{}
	for _, line := range lines {
		for _, name := range line.needs {
			needed[name] = true
		}
	}
	var b strings.Builder
	for _, decl := range exprDecls {
		if needed[decl.name] {
			b.WriteString(decl.source)
			b.WriteByte('\n')
		}
	}
	for _, line := range lines {
		b.WriteString(line.code)
		b.WriteByte('\n')
	}
	return b.String()
}

// shrinkExpr reduces a mismatch to the single line that still differs, re-run on its
// own. If no single line differs, the whole program is the result.
func shrinkExpr(t *testing.T, node string, lines []exprLine, got, want runResult) (string, runResult, runResult) {
	t.Helper()
	index := firstExprDiff(got.stdout, want.stdout)
	if index < 0 || index >= len(lines) {
		index = 0
	}
	order := []int{}
	if index >= 0 && index < len(lines) {
		order = append(order, index)
	}
	for i := range lines {
		if i != index {
			order = append(order, i)
		}
	}
	for _, i := range order {
		source := exprProgram([]exprLine{lines[i]})
		oneGot, oneWant := runExpr(t, node, source)
		if oneGot.exitCode < 0 || oneWant.exitCode < 0 {
			t.Fatalf("shrunk program was killed (pts %d, node %d); not a match\n%s", oneGot.exitCode, oneWant.exitCode, source)
		}
		if oneGot.exitCode != oneWant.exitCode || oneGot.stdout != oneWant.stdout {
			return source, oneGot, oneWant
		}
	}
	return exprProgram(lines), got, want
}

// firstExprDiff is the first stdout line where pts and Node disagree, or -1.
func firstExprDiff(got, want string) int {
	gl, wl := strings.Split(got, "\n"), strings.Split(want, "\n")
	n := len(gl)
	if len(wl) < n {
		n = len(wl)
	}
	for i := 0; i < n; i++ {
		if gl[i] != wl[i] {
			return i
		}
	}
	if len(gl) != len(wl) {
		return n
	}
	return -1
}

// runExpr compiles source with pts and runs it under pts and Node.
func runExpr(t *testing.T, node string, source string) (runResult, runResult) {
	t.Helper()
	dir := t.TempDir()
	// The build cache names the binary from the parent directory and the file.
	// Parallel parts both land in a directory called 001, so the file name has to
	// carry the test name or one run executes the other's binary (ETXTBSY).
	file := strings.ReplaceAll(t.Name(), "/", "_") + "_" + filepath.Base(dir) + ".pts"
	path := filepath.Join(dir, file)
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		t.Fatalf("writing the program: %v", err)
	}
	exe, err := buildProgram(path)
	if err != nil {
		t.Fatalf("compiler error, not a match:\n%v\n%s", err, source)
	}
	return execute(t, dir, nil, exe), runNode(t, node, map[string]string{"main.pts": source}, "main.pts")
}

// storeFuzzDivergence writes source into PTS_FUZZ_STORE when that variable names a
// directory. Unset, it writes nothing, so a CI run cannot dirty the tree.
func storeFuzzDivergence(t *testing.T, source string) {
	t.Helper()
	dir := os.Getenv("PTS_FUZZ_STORE")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Errorf("PTS_FUZZ_STORE: %v", err)
		return
	}
	path := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_")+".pts")
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		t.Errorf("PTS_FUZZ_STORE: %v", err)
	}
}
