package tests

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// suspensionFuzzParts are the fixed seeds for yield and await in operands (H19c).
// The budget, the shrink and the store are the expression generator's. A form that
// is PTS1001 stays out: a loop condition or update, a case label, a later variable
// of one declaration, a default value, an optional chain, yield*, and new of
// anything but a class.
var suspensionFuzzParts = []struct {
	name string
	seed uint64
	kind string
}{
	{"yield", 37, "yield"},
	{"await", 41, "await"},
}

// TestGeneratedSuspensionsMatchNode compares seeded yield and await operands with
// Node (H19c). Each line suspends once or twice. While it is suspended the driver
// changes the values a late read would see: cell, state, rec.b, base.a, src, f,
// bag.m, place and staleNull. A read that runs too early or too late disagrees with
// Node. A difference is shrunk to the smallest of those lines that still differs. A
// crash, a hang or a compiler error fails; it is not a match.
func TestGeneratedSuspensionsMatchNode(t *testing.T) {
	t.Parallel()
	node := findNode(t)
	count := suspensionFuzzCount()
	for _, part := range suspensionFuzzParts {
		t.Run(part.name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(part.seed, 11))
			lines := suspensionLines(rng, count, part.kind)
			source := suspensionProgram(lines)
			got, want := runExpr(t, node, source)
			if got.exitCode < 0 || want.exitCode < 0 {
				t.Fatalf("killed by a signal or the timeout (pts %d, node %d); not a match\npts stderr:\n%s\n%s", got.exitCode, want.exitCode, got.stderr, source)
			}
			if got.exitCode == want.exitCode && got.stdout == want.stdout {
				return
			}
			shrunk, shrunkGot, shrunkWant := shrinkSuspension(t, node, lines, got, want)
			storeFuzzDivergence(t, shrunk)
			t.Fatalf("differs from Node\n--- program\n%s--- pts exit %d\n%s\n--- node exit %d\n%s\n--- pts stderr\n%s\n--- node stderr\n%s",
				shrunk, shrunkGot.exitCode, shrunkGot.stdout, shrunkWant.exitCode, shrunkWant.stdout, shrunkGot.stderr, shrunkWant.stderr)
		})
	}
}

// suspensionProgram is lines, after the class the new-cases construct.
func suspensionProgram(lines []exprLine) string {
	var b strings.Builder
	b.WriteString("class Box {\n  constructor(public a: number, public b: number) {}\n}\n")
	for _, line := range lines {
		b.WriteString(line.code)
		b.WriteByte('\n')
	}
	return b.String()
}

// shrinkSuspension reduces a mismatch to the single line that still differs.
func shrinkSuspension(t *testing.T, node string, lines []exprLine, got, want runResult) (string, runResult, runResult) {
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
		source := suspensionProgram([]exprLine{lines[i]})
		oneGot, oneWant := runExpr(t, node, source)
		if oneGot.exitCode < 0 || oneWant.exitCode < 0 {
			t.Fatalf("shrunk program was killed (pts %d, node %d); not a match\n%s", oneGot.exitCode, oneWant.exitCode, source)
		}
		if oneGot.exitCode != oneWant.exitCode || oneGot.stdout != oneWant.stdout {
			return source, oneGot, oneWant
		}
	}
	return suspensionProgram(lines), got, want
}

// suspensionFuzzCount runs every fixed shape plus at least 16 seeded random lines at
// the default budget so no fixed shape is silently truncated and every default seed
// exercises randomSuspensionBody. PTS_FUZZ_CASES may still raise it up to exprFuzzCasesMax.
func suspensionFuzzCount() int {
	return max(exprFuzzCount(), len(suspensionFixedBodies)+16)
}

// suspensionLines emits count blocks. The first are every supported operand shape;
// the rest vary the operator and the literal. SUS in a body is yield or await.
func suspensionLines(rng *rand.Rand, count int, kind string) []exprLine {
	bodies := append([]string{}, suspensionFixedBodies...)
	if len(bodies) > count {
		bodies = bodies[:count]
	}
	for len(bodies) < count {
		bodies = append(bodies, randomSuspensionBody(rng))
	}
	lines := make([]exprLine, len(bodies))
	for i, body := range bodies {
		lines[i] = exprLine{code: suspensionBlock(kind, body)}
	}
	return lines
}

// suspensionFixedBodies are the shapes the default seed always runs. Each reads
// something the driver changes across the suspension, or records a tick whose
// place in the log is the evaluation order.
var suspensionFixedBodies = []string{
	`const r = tick("L") + (SUS 4); log.push("r:" + show(r));`,
	`const r = (SUS 4) + tick("R"); log.push("r:" + show(r));`,
	`const r = tick("L") + (SUS 4) + tick("R"); log.push("r:" + show(r));`,
	`const r = tick("L") * (SUS 3) - tick("R"); log.push("r:" + show(r));`,
	`const r = tick("L") < (SUS 4); log.push("r:" + show(r));`,
	`const r = f(SUS 4, tick("B")); log.push("r:" + show(r));`,
	`const r = bag.m(SUS 4, tick("B")); log.push("r:" + show(r));`,
	`const r = (tick("C"), f)(SUS 4, tick("B")); log.push("r:" + show(r));`,
	`const called = (a: number, b: number, c: number): number => a + b + c; const r = called(tick("A"), SUS tick("B"), tick("C")); log.push("r:" + show(r));`,
	`const xs = [tick("A"), SUS 4, tick("C")]; log.push("r:" + xs.join(","));`,
	`const o = { a: tick("A"), b: SUS 4, c: tick("C") }; log.push("r:" + o.a + "," + o.b + "," + o.c);`,
	`const o = { [tick("K") === 1 ? "a" : "a"]: (SUS 4), c: tick("C") }; log.push("r:" + o.a + "," + o.c);`,
	`const o = { cell, c: SUS 4 }; log.push("r:" + o.cell + "," + o.c);`,
	"const r = `A${tick(\"A\")}-S${SUS 4}-C${tick(\"C\")}`; log.push(\"r:\" + r);",
	"const r = `${valued}-S${SUS 4}`; log.push(\"r:\" + r);",
	`const xs = [10, 20]; const r = xs[tick("I") - 1] + (SUS 4); log.push("r:" + show(r));`,
	`const box = { get p(): number { return tick("G"); } }; const r = box.p + (SUS 4); log.push("r:" + show(r));`,
	`const before = place; place += SUS 4; log.push("r:" + before + "," + place);`,
	`let x = 1; x += (x = 5, SUS 4); log.push("r:" + show(x));`,
	`let n = 1; const r = n + (n = 9, SUS 4); log.push("r:" + show(r));`,
	`place = 0; place ||= SUS 4; log.push("r:" + place);`,
	`const r = (tick("L") - 1) && (SUS 4); log.push("r:" + show(r));`,
	`const r = tick("L") && (SUS 4); log.push("r:" + show(r));`,
	`const r = 0 || (SUS 4); log.push("r:" + show(r));`,
	`const r = tick("L") === 1 ? (SUS 4) : tick("E"); log.push("r:" + show(r));`,
	`const r = tick("L") === 2 ? tick("T") : (SUS 4); log.push("r:" + show(r));`,
	`const r = (tick("A"), SUS 4, tick("C")); log.push("r:" + show(r));`,
	`const r = (void tick("A"), SUS 4); log.push("r:" + show(r));`,
	`const r = (i++) + (SUS 4); log.push("r:" + show(r));`,
	`const r = (holder.n++) + (SUS 4); log.push("r:" + show(r));`,
	`const r = (("b" in rec) ? 1 : 0) + (SUS 4); log.push("r:" + show(r));`,
	`const r = (valued + 1) + (SUS 4); log.push("r:" + show(r));`,
	`const copied = [...src, SUS 4, tick("T")]; log.push("r:" + copied.join(","));`,
	`const spread = { ...base, c: SUS 4 }; log.push("r:" + spread.a + "," + spread.c);`,
	`const r = SUS (SUS 4); log.push("r:" + show(r));`,
	`place = tick("L") + (SUS 4); log.push("r:" + place);`,
	`const xs = [10, 20]; xs[tick("I") - 1] = SUS 4; log.push("r:" + xs.join(","));`,
	`if (tick("L") + (SUS 4) > 3) { log.push("big"); } else { log.push("small"); }`,
	`switch (tick("L") + (SUS 4)) { case 5: log.push("five"); break; case 8: log.push("eight"); break; default: log.push("def"); }`,
	`for (const x of [SUS 4, tick("R")]) { log.push("o:" + x); }`,
	`const made = new Box(tick("A"), SUS 4); log.push("r:" + made.a + "," + made.b);`,
	`const made = new Box(SUS 4, tick("B")); log.push("r:" + made.a + "," + made.b);`,
	`const r = "p" + (SUS 4); log.push("r:" + r);`,
	`const r = -(tick("L") + (SUS 4)); log.push("r:" + show(r));`,
	`const missing: string | null = null; const r = missing ?? ("p" + (SUS 4)); log.push("r:" + r);`,
	`const present: string | null = "kept"; const r = present ?? ("p" + (SUS 4)); log.push("r:" + r);`,
	`const gone: number | undefined = undefined; const r = gone ?? (SUS 4); log.push("r:" + show(r));`,
	`const pick: string | null = cell === 1 ? null : "kept"; const r = pick ?? ("p" + (SUS 4)); log.push("r:" + r);`,
	`const missing: string | null = null; const r = missing || ("p" + (SUS 4)); log.push("r:" + r);`,
	`const present: string | null = "kept"; const r = present || ("p" + (SUS 4)); log.push("r:" + r);`,
	`const ko: any = { toString(): string { log.push("k:" + state); return "k" + state; } }; const o: Record<string, number> = { [ko]: SUS 4 }; log.push("r:" + JSON.stringify(o));`,
	`const ko: any = { toString(): string { log.push("k:" + state); return "k" + state; } }; const pair = [{ [ko]: 1 } as Record<string, number>, SUS 4]; log.push("r:" + JSON.stringify(pair));`,
	`const xs: string[] = ["a"]; const r = xs[5] === ("p" + (SUS 4)); log.push("r:" + show(r));`,
	`const s = "a"; const r = s[5] >= ("0" + (SUS 4)); log.push("r:" + show(r));`,
	`const xs: string[] = ["a"]; const r = xs[5] + ("p" + (SUS 4)); log.push("r:" + r);`,
	"const xs: string[] = [\"a\"]; const r = `${xs[5]}-${SUS 4}`; log.push(\"r:\" + r);",
	`const o = { a: 1 }; const r = o && (SUS 4); log.push("r:" + show(r));`,
	`const n: number = 1; const r = n ?? ("p" + (SUS 4)); log.push("r:" + show(r));`,
	`const xs: number[] = []; const [a] = xs; const r = String(a ?? ("p" + (SUS 4))); log.push("r:" + r);`,
	`const xs: string[] = []; let [s] = xs; s += (s = "late", "x" + (SUS 4)); log.push("r:" + s);`,
	`const a = SUS 1; const b = staleNull ?? (SUS 4); log.push("r:" + a + "," + b);`,
	"const noteNull = (): null => { log.push(\"n:\" + cell); return null; }; const r = `${noteNull()}-${SUS 4}`; log.push(\"r:\" + r);",
	"const noteVoid = (): void => { log.push(\"v:\" + cell); }; const r = `${noteVoid()}-${SUS 4}`; log.push(\"r:\" + r);",
	`const mbox: { v: Map<string, number> | null } = { v: new Map([["k", 11]]) }; if (mbox.v !== null) { const m = mbox.v && new Map<string, number>([["k", SUS 4]]); log.push("r:" + m.get("k")); }`,
	`if (staleStr !== null) { const a = SUS 1; const s = "a"; const r = s[5] == (SUS 4, staleStr); log.push("r:" + a + "," + show(r)); }`,
	`const ranges: [number, number][] = []; const last = ranges[ranges.length - 1]; if (last && (SUS 4, last[1] > 0)) { log.push("hit"); } else { log.push("miss"); }`,
	`const m = "a".match(/(a)(b)?/)!; const seen: string[] = []; m[2] && seen.push(m[2] + (SUS 4)); const r = (m[2] && (SUS 4, m[2].length)) ?? -1; log.push("r:" + seen.length + "," + r);`,
	`const g1 = { get x(): number { return 9; } }; const g2 = { get x(): number { return 2; } }; const gbox: { v: typeof g1 | null } = { v: g1 }; if (gbox.v !== null) { const r = (gbox.v && (SUS 4, g2)) ?? g1; log.push("r:" + r.x); }`,
	// the falsy left that && keeps may be an undefined tsc doesn't know of (D-246)
	`const xs: string[] = []; const s = xs[0]; const r = s && "p" + (SUS 4); log.push("r:" + r + "," + (r ?? "none"));`,
	`const xs: string[] = ["a"]; const s = xs[0]; const r = s && "p" + (SUS 4); log.push("r:" + r + "," + (r ?? "none"));`,
	`const xs: string[] = []; const s = xs[0]; const r = cell === 1 ? s && s.length + (SUS 4) : 0; log.push("r:" + r);`,
	`const xs: string[] = []; const s = xs[0]; const r = (s && s.length > (SUS 4)) || tick("R"); log.push("r:" + show(r));`,
	`const xs: string[] = []; const s = xs[0]; const o: { a?: string; b: number } = { a: s && s.trim(), b: SUS 4 }; log.push("r:" + JSON.stringify(o));`,
	`const xs: string[] = []; const s = xs[0]; const g = (a: string | undefined, b: number): string => a + ":" + b; log.push("r:" + g(s && s.trim(), SUS 4));`,
	`const rows: { n: number }[] = []; const row = rows[0]; let n = 1; n += row && row.n + (SUS 4); log.push("r:" + show(n));`,
	`if (staleStr !== null) { const r = staleStr && "p" + (SUS 4); log.push("r:" + r); }`,
	// an operation on the type of what the suspension gives
	`const r = (SUS 4).toFixed(tick("D")); log.push("r:" + r);`,
	`const xs = [10, 20]; const r = xs[(SUS 4) & 1]; log.push("r:" + show(r));`,
	`const xs = [10, 20]; xs[(SUS 4) & 1] = tick("V"); log.push("r:" + xs.join(","));`,
	`const o = { a: 3, b: 5 }; const r = (tick("O"), o)[(SUS 4) > 5 ? "a" : "b"]; log.push("r:" + show(r));`,
	`const ranges: [number, number][] = []; const last = ranges[ranges.length - 1]; if ((last && last[1] > 0) && (SUS 4) > 0) { log.push("hit"); } else { log.push("miss"); }`,
	`const m = "a".match(/(a)(b)?/)!; const seen: string[] = []; m[2] && m[2].length > 0 && seen.push(m[2] + (SUS 4)); log.push("r:" + seen.length);`,
	`const xs: string[] = []; const [a] = xs; const o: { p?: string | number; q: number } = { p: (tick("P"), a && 4), q: SUS 4 }; log.push("r:" + String(o.p) + "," + o.q);`,
}

var suspensionOps = []string{"+", "-", "*"}
var suspensionCmps = []string{"<", "<=", ">", ">=", "===", "!=="}

// randomSuspensionBody is one of the arithmetic, call, array, short-circuit, compound,
// template, object, conditional or comma shapes with a fresh operator and literal, or a
// `&&` whose left may be missing.
// It stays inside the fixed shapes' syntax.
func randomSuspensionBody(rng *rand.Rand) string {
	n := 1 + rng.IntN(8)
	switch rng.IntN(11) {
	case 0:
		op := suspensionOps[rng.IntN(len(suspensionOps))]
		return fmt.Sprintf("const r = tick(\"L\") %s (SUS %d) %s tick(\"R\"); log.push(\"r:\" + show(r));", op, n, op)
	case 1:
		op := suspensionCmps[rng.IntN(len(suspensionCmps))]
		return fmt.Sprintf("const r = tick(\"L\") %s (SUS %d); log.push(\"r:\" + show(r));", op, n)
	case 2:
		return fmt.Sprintf("const called = (a: number, b: number, c: number): number => a + b + c; const r = called(tick(\"A\"), SUS %d, tick(\"C\")); log.push(\"r:\" + show(r));", n)
	case 3:
		return fmt.Sprintf("const xs = [tick(\"A\"), SUS %d, tick(\"C\")]; log.push(\"r:\" + xs.join(\",\"));", n)
	case 4:
		return fmt.Sprintf("const r = (tick(\"A\"), SUS %d, tick(\"C\")); log.push(\"r:\" + show(r));", n)
	case 5:
		return fmt.Sprintf("let x = %d; x += (x = %d, SUS %d); log.push(\"r:\" + show(x));", n, n+4, n)
	case 6:
		return fmt.Sprintf("const r = `${tick(\"A\")}-${SUS %d}-${cell}`; log.push(\"r:\" + r);", n)
	case 7:
		return fmt.Sprintf("const o = { a: tick(\"A\"), b: SUS %d, c: cell }; log.push(\"r:\" + o.a + \",\" + o.b + \",\" + o.c);", n)
	case 8:
		return fmt.Sprintf("const pick: number | null = cell === %d ? null : %d; const r = pick ?? (SUS %d); log.push(\"r:\" + show(r));", 1+rng.IntN(2), n+10, n)
	case 9:
		return fmt.Sprintf("const xs: number[] = [0, 3]; const x = xs[%d]; const r = x && (SUS %d) + x; log.push(\"r:\" + r + (r === undefined));", rng.IntN(3), n)
	default:
		return fmt.Sprintf("const made = new Box(tick(\"A\"), SUS %d); log.push(\"r:\" + made.a + \",\" + made.b);", n)
	}
}

// suspensionBlock is one self-contained program block. kind is "yield" or "await".
// The generator is driven by next(7); the async function is started, then the
// values are changed, then it is awaited. SUS in body is the keyword.
func suspensionBlock(kind, body string) string {
	keyword := "yield"
	if kind == "await" {
		keyword = "await"
	}
	body = strings.ReplaceAll(body, "SUS", keyword)
	if kind == "await" {
		return suspensionHead + "  const p = (async (): Promise<number> => {\n" + body + "\n    return 0;\n  })();\n" + awaitDriver
	}
	return suspensionHead + "  const g = function* (): Generator<number, number, number> {\n" + body + "\n    return 0;\n  };\n" + yieldDriver
}

// suspensionHead declares the values the driver changes while a block is suspended,
// and the tick log that records which operand ran.
const suspensionHead = `{
  const log: string[] = [];
  let cell = 1;
  let state = 1;
  let place = 3;
  let staleNull: number | null = null;
  let staleStr: string | null = "x";
  let i = 5;
  const holder = { n: 5 };
  const rec: Record<string, number> = {};
  let base: { a: number } = { a: 1 };
  const src: number[] = [1];
  let f = (a: number, b: number): number => a + b + 100;
  const bag: { m: (a: number, b: number) => number } = { m: (a, b) => a + b + 100 };
  const tick = (label: string): number => { log.push(label + ":" + cell); return cell; };
  const show = (v: number | string | boolean): string => { if (v === true) return "true"; if (v === false) return "false"; return String(v); };
  const valued: any = { valueOf(): number { log.push("v:" + state); return state; }, toString(): string { log.push("t:" + state); return "T"; } };
`

// yieldDriver resumes the generator with 7, after changing what a late read sees.
// The log line records i and holder.n as they were at the yield.
const yieldDriver = `  const it = g();
  let step = it.next();
  let guard = 0;
  while (!step.done && guard < 4) {
    log.push("y:" + step.value + ":i" + i + ":n" + holder.n);
    cell = 2;
    state = 9;
    rec.b = 1;
    base.a = 8;
    src.push(9);
    f = (a: number, b: number): number => a + b;
    bag.m = (a: number, b: number): number => a + b;
    place = 5;
    staleNull = 3;
    staleStr = null;
    step = it.next(7);
    guard++;
  }
  console.log(log.join(" "));
}
`

// awaitDriver changes the same values after the async function has suspended and
// before it resumes. A function that never awaits still logs "sus", after its body.
const awaitDriver = `  log.push("sus:i" + i + ":n" + holder.n);
  cell = 2;
  state = 9;
  rec.b = 1;
  base.a = 8;
  src.push(9);
  f = (a: number, b: number): number => a + b;
  bag.m = (a: number, b: number): number => a + b;
  place = 5;
  staleNull = 3;
  staleStr = null;
  await p;
  console.log(log.join(" "));
}
`
