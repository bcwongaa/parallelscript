package tests

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// builtinFuzzParts are the fixed seeds for array and string built-ins on unions
// and tuples (H19b). They stay outside TestGeneratedStringCorpusMatchesNode,
// which already walks String's methods on random strings.
var builtinFuzzParts = []struct {
	name string
	seed uint64
	kind string
}{
	{"array", 29, "array"},
	{"string", 31, "string"},
}

// TestGeneratedBuiltinsMatchNode compares seeded array, tuple and string built-ins
// with Node (H19b). The budget, the shrink and the store are the expression
// generator's. A crash, a hang or a compiler error fails; it is not a match.
func TestGeneratedBuiltinsMatchNode(t *testing.T) {
	t.Parallel()
	node := findNode(t)
	count := exprFuzzCount()
	for _, part := range builtinFuzzParts {
		t.Run(part.name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(part.seed, 11))
			var lines []exprLine
			if part.kind == "array" {
				lines = arrayBuiltinLines(rng, count)
			} else {
				lines = stringBuiltinLines(rng, count)
			}
			source := builtinProgram(lines)
			got, want := runExpr(t, node, source)
			if got.exitCode < 0 || want.exitCode < 0 {
				t.Fatalf("killed by a signal or the timeout (pts %d, node %d); not a match\npts stderr:\n%s\n%s", got.exitCode, want.exitCode, got.stderr, source)
			}
			if got.exitCode == want.exitCode && got.stdout == want.stdout {
				return
			}
			shrunk, shrunkGot, shrunkWant := shrinkBuiltin(t, node, lines, got, want)
			storeFuzzDivergence(t, shrunk)
			t.Fatalf("differs from Node\n--- program\n%s--- pts exit %d\n%s\n--- node exit %d\n%s\n--- pts stderr\n%s\n--- node stderr\n%s",
				shrunk, shrunkGot.exitCode, shrunkGot.stdout, shrunkWant.exitCode, shrunkWant.stdout, shrunkGot.stderr, shrunkWant.stderr)
		})
	}
}

// builtinProgram is lines, with JoinHint in front when a line names it.
func builtinProgram(lines []exprLine) string {
	needed := map[string]bool{}
	for _, line := range lines {
		for _, name := range line.needs {
			needed[name] = true
		}
	}
	var b strings.Builder
	if needed["JoinHint"] {
		b.WriteString("class JoinHint {\n  valueOf(): number { return 7; }\n  toString(): string { return \"S\"; }\n}\n")
	}
	for _, line := range lines {
		b.WriteString(line.code)
		b.WriteByte('\n')
	}
	return b.String()
}

// shrinkBuiltin reduces a mismatch to the single line that still differs.
func shrinkBuiltin(t *testing.T, node string, lines []exprLine, got, want runResult) (string, runResult, runResult) {
	t.Helper()
	index := firstExprDiff(got.stdout, want.stdout)
	if index < 0 || index >= len(lines) {
		index = 0
	}
	order := []int{index}
	for i := range lines {
		if i != index {
			order = append(order, i)
		}
	}
	for _, i := range order {
		source := builtinProgram([]exprLine{lines[i]})
		oneGot, oneWant := runExpr(t, node, source)
		if oneGot.exitCode < 0 || oneWant.exitCode < 0 {
			t.Fatalf("shrunk program was killed (pts %d, node %d); not a match\n%s", oneGot.exitCode, oneWant.exitCode, source)
		}
		if oneGot.exitCode != oneWant.exitCode || oneGot.stdout != oneWant.stdout {
			return source, oneGot, oneWant
		}
	}
	return builtinProgram(lines), got, want
}

// arrayBuiltinLines emits count statements. The first ones always cover a union
// array, a tuple (an optional element, with, toSpliced, flat and a number tuple's
// default sort), a string[] | number[], a nested union, a class whose toString and
// valueOf disagree, and the copying methods. Two lines assign a tuple element inside
// an argument of with, toSpliced or toSorted, which must see the new element. A
// literal hole is not among them.
func arrayBuiltinLines(rng *rand.Rand, count int) []exprLine {
	lines := []exprLine{
		{`{ const a: (string | number)[] = ["a", 1, "bb", 2, "a"]; console.log(a.length, a.at(-1), a.at(9), a.slice(1, 3).join("|"), a.concat([0, "z"]).join("|")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "bb", 2, "a"]; console.log(a.join("-"), a.join(), String(a), a.indexOf(1), a.includes("a"), a.lastIndexOf("a")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "bb", 2, "a"]; console.log(a.toReversed().join("|"), a.with(1, "W").join("|")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "bb", 2, "a"]; console.log(a.map(x => typeof x).join(",")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "bb", 2, "a"]; console.log(a.filter((x): x is string => typeof x === "string").join(",")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "bb", 2, "a"]; console.log(a.find(x => typeof x === "number"), a.findIndex(x => x === "bb")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "bb", 2, "a"]; console.log(a.some(x => x === ""), a.every(x => x !== "no")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "bb", 2, "a"]; console.log(a.reduce((n: number, x) => n + (typeof x === "number" ? x : 0), 0)); }`, nil},
		{`{ const a: (string | null)[] = ["a", null, "b"]; console.log(a.join(","), a.filter(x => x !== null).join(","), a.at(1) === null); }`, nil},
		{`{ const t: [string, number, string | null] = ["a", 2, null]; console.log(t.length, t[0], t.at(-1) === null, t.slice(1).join("|"), t.join(","), t.concat(["z"]).join("|")); }`, nil},
		{`{ const t: [string, number, string | null] = ["a", 2, null]; console.log(t.indexOf(2), t.includes(null), t.toReversed().join("|")); }`, nil},
		{`{ const n: (string | number[])[] = ["a", [1, 2], "b"]; console.log(n.flat().join("|")); }`, nil},
		{`{ console.log((["a", 1, "b"] as (string | number)[]).flatMap(x => [x, x]).join("|")); }`, nil},
		{`{ const a: (string | JoinHint)[] = [new JoinHint(), "a", new JoinHint()]; console.log(a.join(","), String(a), a.toString(), a.map(x => String(x)).join("|")); }`, []string{"JoinHint"}},
		{`{ const t: [JoinHint, string] = [new JoinHint(), "a"]; console.log(t.join(","), t.with(0, new JoinHint()).join("|"), t.toSpliced(1, 1, "z").join("|"), t.join(",")); }`, []string{"JoinHint"}},
		{`{ const a: (string | number | undefined)[] = ["a", undefined, 1]; console.log(a.join("|"), a.map(x => x === undefined ? "_" : String(x)).join(","), a.length); }`, nil},
		{`{ const a: (string | number)[] = ["b", 1, "a", 10]; console.log(a.toSorted().join("|"), a.toSorted((x, y) => (String(x) < String(y) ? -1 : String(x) > String(y) ? 1 : 0)).join("|")); }`, nil},
		{`{ const a: (string | number)[] = ["b", 1, "a", 10]; console.log(a.findLast(x => typeof x === "string"), a.findLastIndex(x => typeof x === "number"), a.reduceRight((s: string, x) => s + String(x), "")); }`, nil},
		{`{ const t: [string, number?] = ["a"]; console.log(t.length, t.with(0, "b").join(","), t.toSpliced(0, 0, "z").join("|"), t.toSorted().join(","), t.join(",")); }`, nil},
		{`{ const t: [number, number, number] = [1, 10, 2]; console.log(t.toSorted().join(","), t.with(-1, 9).join("|"), t.toSpliced(1, 0, 7).join("|"), t.toSpliced(-1, 1, 4).join("|"), t.join(",")); }`, nil},
		{`{ let t: [number, number] = [1, 2]; console.log(t.with(0, (t[1] = 9, 5)).join("|"), t.join(",")); }`, nil},
		{`{ let t: [number, number] = [10, 2]; console.log(t.toSpliced(0, 0, (t[1] = 9, 7)).join("|"), t.toSorted((t[0] = 1, (x: number, y: number) => x - y)).join("|"), t.join(",")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "b"]; console.log(a.toSpliced(1, 1, "W").join("|"), a.toSpliced(0, 0, 0).join("|"), a.join(",")); }`, nil},
		{`{ const a: (string | number)[] = ["a", 1, "a", 1]; console.log(a.indexOf("a", 1), a.lastIndexOf(1, 2), a.includes("a", 2)); }`, nil},
		{`{ const t: [number, number] = [3, 4]; console.log(t.reduce((n, x) => n + x), t.map(x => typeof x).join(",")); }`, nil},
		{`{ const t: [string, number[]] = ["a", [1, 2]]; console.log(t.flat().join("|"), t.concat(["z"]).join(",")); }`, nil},
		{"function both(x: string[] | number[]) {\n\tconst y = x.slice(0, 2);\n\tconsole.log(y.join(\"|\"), x.toReversed().join(\"|\"), x.at(-1), x.length);\n}\nboth([\"b\", \"a\", \"c\"]);\nboth([10, 2, 1]);", nil},
	}
	elems := []string{`"a"`, "1", `"bb"`, "0", `""`, "10"}
	for len(lines) < count {
		lines = append(lines, randomArrayLine(rng, elems))
	}
	return lines
}

// randomArrayLine is one method on a fresh (string | number)[] of one to five elements.
// Indexes passed to with stay inside the array; at and slice may land anywhere nearby.
func randomArrayLine(rng *rand.Rand, elems []string) exprLine {
	n := 1 + rng.IntN(5)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = elems[rng.IntN(len(elems))]
	}
	list := strings.Join(parts, ", ")
	at := rng.IntN(n)
	ops := []string{
		"a.length",
		fmt.Sprintf("a.at(%d)", rng.IntN(n+2)-n),
		fmt.Sprintf("a.slice(%d, %d).join(\"|\")", rng.IntN(n+1)-1, rng.IntN(n+1)),
		fmt.Sprintf("a.concat([%s]).join(\"|\")", elems[rng.IntN(len(elems))]),
		"a.join(\"-\")",
		"a.join()",
		"String(a)",
		fmt.Sprintf("a.indexOf(%s)", elems[rng.IntN(len(elems))]),
		fmt.Sprintf("a.includes(%s)", elems[rng.IntN(len(elems))]),
		fmt.Sprintf("a.lastIndexOf(%s)", elems[rng.IntN(len(elems))]),
		"a.toReversed().join(\"|\")",
		"a.toSorted().join(\"|\")",
		fmt.Sprintf("a.with(%d, \"W\").join(\"|\")", at),
		"a.map(x => typeof x).join(\",\")",
		"a.filter((x): x is string => typeof x === \"string\").join(\",\")",
		"a.find(x => typeof x === \"number\")",
		"a.some(x => x === \"\")",
		"a.every(x => x !== \"no\")",
		"a.reduce((k: number, x) => k + (typeof x === \"number\" ? 1 : 0), 0)",
	}
	op := ops[rng.IntN(len(ops))]
	return exprLine{fmt.Sprintf("{ const a: (string | number)[] = [%s]; console.log(%s); }", list, op), nil}
}

// stringBuiltinLines emits count statements. The first ones always cover a union
// of string literals (including "" and a string with spaces), a string | string[],
// a string | number[] and an argument typed number | undefined or string | undefined.
// They do not repeat the string corpus's random strings.
func stringBuiltinLines(rng *rand.Rand, count int) []exprLine {
	lines := []exprLine{
		{`{ const s: "ab" | "cd" | " a " = "ab"; console.log(s.length, s.at(-1), s.slice(0, 1), s.substring(1), s.charAt(0)); }`, nil},
		{`{ const s: "ab" | "cd" | " a " = "ab"; console.log(s.indexOf("b"), s.includes("a"), s.startsWith("a"), s.endsWith("b")); }`, nil},
		{`{ const s: "ab" | "cd" | " a " = "ab"; console.log(s.concat("z"), s.padStart(4, "x"), s.repeat(2), s.toUpperCase(), s.split("").join(".")); }`, nil},
		{`{ const s: "ab" | "cd" | " a " = "ab"; console.log(s.replace("a", "A"), s.replaceAll("b", "B"), s.trim()); }`, nil},
		{`{ const s: "ab" | "cd" | " a " = "cd"; console.log(s.slice(1), s.padEnd(4, "y"), s.toLowerCase(), s.split("c").join("|")); }`, nil},
		{`function showSlice(x: string | string[]) { const y = x.slice(0, 2); console.log(typeof y === "string" ? y : y.join("|"), x.indexOf("b"), x.includes("a"), x.at(1)); }
showSlice(["a", "bb", "c"]);
showSlice("abcd");`, nil},
		{`{ const i: number | undefined = 1; const sep: string | undefined = "-"; console.log("abcd".slice(i, 3), ["a", "b", "c"].join(sep)); }`, nil},
		{`{ const s: "ab" | "cd" = "ab"; console.log(s.replace("a", (m, i) => m + i), s.split("", 2).join("."), "a,b".split(",", 1).join("|")); }`, nil},
		{`function showNum(x: string | number[]) { const y = x.slice(0, 2); console.log(typeof y === "string" ? y : y.join("|"), x.at(1)); }
showNum("abcd");
showNum([1, 2, 3]);`, nil},
		{`{ const s: "ab" | "cd" | "" = ""; console.log(s.length, s.padEnd(2, "y"), s.repeat(3), s.concat("z"), s.split("").join(".")); }`, nil},
		{`{ const s: "ab" | " a " = " a "; console.log(s.trim(), s.trimStart(), s.trimEnd(), s.padStart(4, "x"), s.charAt(1), s.charCodeAt(1)); }`, nil},
	}
	lits := []string{`"ab"`, `"cd"`, `" a "`, `"a,b"`, `""`}
	for len(lines) < count {
		lines = append(lines, randomStringLine(rng, lits))
	}
	return lines
}

// randomStringLine calls one string method on a literal held as a union of literals,
// so the call is not the plain string the string corpus already generates.
func randomStringLine(rng *rand.Rand, lits []string) exprLine {
	lit := lits[rng.IntN(len(lits))]
	n := rng.IntN(4)
	ops := []string{
		fmt.Sprintf("s.length"),
		fmt.Sprintf("s.at(%d)", n-1),
		fmt.Sprintf("s.slice(%d, %d)", n, n+rng.IntN(3)),
		fmt.Sprintf("s.substring(%d)", n),
		fmt.Sprintf("s.charAt(%d)", n),
		fmt.Sprintf("s.indexOf(%s)", lits[rng.IntN(len(lits))]),
		fmt.Sprintf("s.includes(%s)", lit),
		fmt.Sprintf("s.startsWith(%s)", lit),
		fmt.Sprintf("s.endsWith(%s)", lit),
		fmt.Sprintf("s.concat(%s)", lit),
		fmt.Sprintf("s.padStart(%d, \"x\")", n+1),
		fmt.Sprintf("s.repeat(%d)", n),
		"s.toUpperCase()",
		"s.toLowerCase()",
		"s.trim()",
		fmt.Sprintf("s.split(\"\").join(\".\")"),
		fmt.Sprintf("s.replace(\"a\", \"A\")"),
		fmt.Sprintf("s.split(\"a\", %d).join(\"|\")", n),
	}
	op := ops[rng.IntN(len(ops))]
	return exprLine{fmt.Sprintf("{ const s: \"ab\" | \"cd\" | \" a \" | \"a,b\" | \"\" = %s; console.log(%s); }", lit, op), nil}
}
