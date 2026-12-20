package tests

import (
	"testing"

	"gotest.tools/v3/assert"
)

func TestExpectBlockBecomesExpectedStdout(t *testing.T) {
	t.Parallel()
	spec, err := parseSpec("console.log(1);\n// expect:\n// 1\n//\n//   indented\nconsole.log(2);\n// not output\n")

	assert.NilError(t, err)
	assert.Equal(t, *spec.stdout, "1\n\n  indented\n")
}

func TestADirectiveEndsTheExpectBlock(t *testing.T) {
	t.Parallel()
	spec, err := parseSpec("// expect:\n// before\n// exit: 1\n// stderr: boom\n")

	assert.NilError(t, err)
	assert.Equal(t, *spec.stdout, "before\n")
	assert.Equal(t, spec.exitCode, 1)
	assert.DeepEqual(t, spec.stderr, []string{"boom"})
}

func TestDirectivesAreCollected(t *testing.T) {
	t.Parallel()
	spec, err := parseSpec("// exit: 1\n// stderr: Uncaught RangeError\n// stderr: second\n// error: TS2322\n// no-diff: prints a pointer\n// skip: known issue\n")

	assert.NilError(t, err)
	assert.Assert(t, spec.stdout == nil)
	assert.Equal(t, spec.exitCode, 1)
	assert.DeepEqual(t, spec.stderr, []string{"Uncaught RangeError", "second"})
	assert.DeepEqual(t, spec.errors, []string{"TS2322"})
	assert.Equal(t, spec.noDiff, "prints a pointer")
	assert.Equal(t, spec.skip, "known issue")
}

func TestSkipCausesStartWithTheirCategory(t *testing.T) {
	t.Parallel()
	assert.Equal(t, skipCategory("by design: D-038: reads past the end"), "by design")
	assert.Equal(t, skipCategory("unsupported: PTS1001: recursive tuple types"), "unsupported")
	assert.Equal(t, skipCategory("bug: converting string to number"), "bug")
	assert.Equal(t, skipCategory("diverges: an adapter"), "")
	assert.Equal(t, skipCategory("by design (D-038)"), "")
}

func TestMalformedDirectivesAreErrors(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"// expect:\n// a\nx;\n// expect:\n// b\n", "// expect: inline\n", "// exit: one\n", "// no-diff:\n", "// skip:\n"} {
		_, err := parseSpec(source)
		assert.Assert(t, err != nil, "accepted %q", source)
	}
}

func TestPtsFeaturesAreNotPlainTypeScript(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`import { Mutex } from "pts:sync";`,
		`import { join } from "pts:path"; import { range } from "pts:parallel";`,
		`const r = await parallel work();`,
		"const xs = [1, 2];\nconst s = xs.par.sum();",
		`let n: int = 1;`,
		`const b = x as u8;`,
		`const m = new Map<string, i64>();`,
	} {
		assert.Assert(t, !isPlainTypeScript(t, source), "%q is PTS-only", source)
	}
}

func TestOrdinaryTypeScriptIsPlain(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`const interval = 5; console.log("int", interval);`,
		"// runs parallel to the other test\nconsole.log(1);",
		`const parse = 1; console.log(parse);`,
		`import { join } from "pts:path"; import process from 'pts:process';`,
	} {
		assert.Assert(t, isPlainTypeScript(t, source), "%q is plain TypeScript", source)
	}
}

// The plain-TypeScript check reads the program's syntax, not its text (H18, V02): a word
// in a string, a template, a regular expression or a comment, an object key, and
// `parallel`, `par` or a number type's name as a name the program declares are plain
// TypeScript. The first four cases are the shapes that made the regex check skip five
// corpus programs that print what Node prints.
func TestFeatureWordsOutsideFeaturesArePlainTypeScript(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, source string }{
		{"a string element (lcs_diff, word_search_puzzle)", "const words = [\"compiler\", \"parallel\"];\nconsole.log(words.length);"},
		{"strings in a tuple (debounce_throttle_clock)", "const keys: [number, string][] = [[150, \"par\"], [1200, \"parallel\"]];\nconsole.log(keys);"},
		{"a template literal (spell_suggest)", "const corpus = `compiler parallel script`;\nconsole.log(corpus);"},
		{"an object key after a comma (memento_game_save)", "const stats = { str: 8, int: 12 };\nconsole.log(stats.int);"},
		{"a pts: module named in a string", "console.log(\"pts:sync\", 'pts:parallel');"},
		{"casts written in strings", "console.log(\"x as int\", `y: u8`);"},
		{"a regular expression", "console.log(/parallel/.test(\"in parallel\"));"},
		{"comments", "// runs in parallel with xs.par\n/* const n: int = 1; import \"pts:sync\"; */\nconsole.log(1);"},
		{"parallel as a variable", "const parallel = { level: 2 };\nconsole.log(parallel.level, typeof parallel);"},
		{"parallel as a parameter", "function count(parallel: number): number { return parallel + 1; }\nconsole.log(count(1));"},
		{"parallel as an imported name", "import { parallel } from \"./tasks.pts\";\nconsole.log(parallel(1));"},
		{"parallel as a property", "class Job { parallel = true; }\nconsole.log(new Job().parallel, { parallel: 1 }.parallel);"},
		{"parallel as a label", "parallel: for (const x of [1, 2]) { if (x === 2) break parallel; console.log(x); }"},
		{"par as the program's own property", "class Pair { par = 4; }\nconsole.log(new Pair().par);"},
		{"par as the program's own object key", "const options = { par: [1, 2] };\nconsole.log(options.par.length);"},
		{"int as the program's own type", "type int = number;\nconst half: int = 7 / 2;\nconsole.log(half);"},
		{"int as a type parameter", "function same<int>(x: int): int { return x; }\nconsole.log(same(1));"},
		{"int as a variable after a comma", "const int = 3;\nconsole.log(Math.max(1, int));"},
		{"Node's pts: modules", "import { join } from \"pts:path\";\nimport assert from \"pts:assert\";\nimport { readFileSync } from \"pts:fs\";\nimport { readFile } from \"pts:fs/promises\";\nimport process from \"pts:process\";"},
		{"Node's pts: module in export * from", "export * from \"pts:path\";"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.Assert(t, isPlainTypeScript(t, test.source), "plain TypeScript taken for ParallelScript:\n%s", test.source)
		})
	}
}

// Each ParallelScript feature of docs/SPEC.md §1.1 is found wherever the syntax allows it
// (H18): `parallel` as the keyword or as the prelude's function, `.par` read as a member
// (`.par`, `?.par`, `["par"]`; not by destructuring, which pts rejects: PTS1001), a number
// type in every type position, a pts: module that isn't Node's in every
// statement that names a module, and features after a string or a regular expression
// holding `//` or `/*`, which the regex check took for comments.
func TestParallelScriptFeaturesAreFoundInEverySyntacticPosition(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, source string }{
		{"parallel e", "const work = () => 1;\nconst result = await parallel work();"},
		{"parallel for", "parallel for (const i of [1, 2]) { console.log(i); }"},
		{"parallel(task), the prelude's function", "const pending = parallel(() => 1);"},
		{"parallel passed as a value", "const pending = [() => 1].map(parallel);"},
		{"parallel in a shorthand property", "const tools = { parallel };"},
		{"a .par view", "const total = [1, 2].par.sum();"},
		{"a ?.par view", "const xs: number[] | undefined = [1];\nconsole.log(xs?.par.sum());"},
		{"a .par view read by element access", "const total = [1, 2][\"par\"].sum();"},
		{"a .par view in a template's substitution", "console.log(`${[1, 2].par.sum()}`);"},
		{"as int", "const n = 300 as int;"},
		{"x: i32", "let x: i32 = 1;"},
		{"Array<u8>", "const bytes: Array<u8> = [];"},
		{"type X = int", "type Count = int;"},
		{"a type parameter's default", "function first<T = u16>(xs: T[]): T { return xs[0]; }"},
		{"readonly int[]", "const xs: readonly int[] = [1];"},
		{"satisfies u8", "const b = 7 satisfies u8;"},
		{"a function type's result", "type Next = (n: number) => int;"},
		{"a tuple's first element type", "const pair: [int, string] = [1, \"a\"];"},
		{"import from pts:sync", "import { Mutex } from \"pts:sync\";"},
		{"export from pts:parallel", "export { range } from \"pts:parallel\";"},
		{"export * from pts:sync", "export * from \"pts:sync\";"},
		{"a dynamic import of pts:sync", "const sync = await import(\"pts:sync\");"},
		{"an import type of pts:sync", "type Lock = import(\"pts:sync\").Mutex;"},
		{"a declare module augmenting pts:sync", "declare module \"pts:sync\" { interface Mutex { label: string } }"},
		{"a number type after a URL on its line", "const url = \"http://example.com\", n: int = 1;"},
		{"a number type after a regular expression ending in // on its line", "const scheme = /https?:\\/\\//, n: int = 1;"},
		{"a .par view between strings that look like a comment", "const glob = \"src/*.pts\";\nconst total = [1, 2].par.sum();\nconst close = \"*/\";"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.Assert(t, !isPlainTypeScript(t, test.source), "ParallelScript taken for plain TypeScript:\n%s", test.source)
		})
	}
}

// A name a program declares hides the prelude's only in the declaration's scope (H18): the
// prelude's `parallel` and number types are still found outside that scope, which a
// detector that collects the names declared anywhere in the module misses.
func TestPreludeNamesOutsideTheirShadowingScopeAreParallelScript(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, source string }{
		{"parallel declared as a parameter", "function count(parallel: number): number { return parallel + 1; }\nconst pending = parallel(() => count(1));"},
		{"parallel declared in a block", "{ const parallel = 1; console.log(parallel); }\nconst pending = [() => 1].map(parallel);"},
		{"int declared in a function", "function label(): string { type int = string; const s: int = \"a\"; return s; }\nconst n: int = 1;"},
		{"int declared as a type parameter", "function same<int>(x: int): int { return x; }\nconst n: int = same(1);"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.Assert(t, !isPlainTypeScript(t, test.source), "ParallelScript taken for plain TypeScript:\n%s", test.source)
		})
	}
}

// Node's copy of a program renames module specifiers only (H18): a string that holds a
// pts: module's name or a relative .pts path after `from` prints the same under Node,
// so a program the syntax-based check now compares doesn't differ from Node by its copy.
func TestNodeCopyRenamesOnlyModuleSpecifiers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, source, want string }{
		{"imports", "import { join } from \"pts:path\";\nimport { f } from \"./lib/f.pts\";\nconst m = await import(\"./m.pts\");", "import { join } from \"node:path\";\nimport { f } from \"./lib/f.mts\";\nconst m = await import(\"./m.mts\");"},
		{"a string holding a Node pts: module", "console.log(\"pts:path\");", "console.log(\"pts:path\");"},
		{"a string holding another pts: module", "console.log(\"pts:sync\");", "console.log(\"pts:sync\");"},
		{"a string holding a relative path after from", "console.log(\"copied from './notes.pts'\");", "console.log(\"copied from './notes.pts'\");"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, nodeModuleSource(test.source), test.want)
		})
	}
}

// A `.par` read is a view where it names the prelude's par (H18, D-242), even where the
// program declares a par member of its own; a par member another module declares is the
// program's.
func TestParReadsAreViewsOnlyWhereTheyNameThePreludesPar(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		modules map[string]string
		plain   bool
	}{
		{"a class's par property", map[string]string{"main.pts": "class Pair { par = 4; }\nconsole.log(new Pair().par);"}, true},
		{"a class's par property beside a view", map[string]string{"main.pts": "class Pair { par = 4; }\nconsole.log(new Pair().par, [1, 2].par.sum());"}, false},
		{"an object literal's par key beside a view", map[string]string{"main.pts": "const options = { par: 2 };\nconsole.log(options.par, [1, 2].par.sum());"}, false},
		{"a par member another module declares", map[string]string{
			"main.pts": "import { Pair } from \"./pair.pts\";\nconsole.log(new Pair().par);",
			"pair.pts": "export class Pair { par = 4; }",
		}, true},
		{"a view in a module the entry imports", map[string]string{
			"main.pts":  "import { total } from \"./total.pts\";\nconsole.log(total);",
			"total.pts": "export const total = [1, 2].par.sum();",
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			features, err := programFeatures("main.pts", test.modules)
			assert.NilError(t, err)
			assert.Equal(t, len(features) == 0, test.plain, "features: %q", features)
		})
	}
}

// Names a program declares or reads from its own data are its own (H18 review 1): exported
// declarations, a namespace's members, enum members, members named by string literals or
// computed keys, and a par read through any or a record. The checker resolves each, so
// none hides a comparison with Node.
func TestNamesTheProgramDeclaresArePlainTypeScript(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		modules map[string]string
	}{
		{"export function parallel", map[string]string{"main.pts": "export function parallel(tasks: number[]): number { return tasks.length; }\nconsole.log(parallel([1, 2]));"}},
		{"export const parallel", map[string]string{"main.pts": "export const parallel = (n: number) => n;\nconsole.log(parallel(1));"}},
		{"export let parallel, assigned", map[string]string{"main.pts": "export let parallel = 1;\nparallel = 2;\nconsole.log(parallel);"}},
		{"export class parallel", map[string]string{"main.pts": "export class parallel { static run() { return 1; } }\nconsole.log(parallel.run());"}},
		{"export enum parallel", map[string]string{"main.pts": "export enum parallel { a }\nconsole.log(parallel.a);"}},
		{"export default function parallel", map[string]string{"main.pts": "export default function parallel(n: number) { return n; }\nconsole.log(parallel(2));"}},
		{"an exported overloaded parallel", map[string]string{"main.pts": "export function parallel(a: number): number;\nexport function parallel(a: string): string;\nexport function parallel(a: any): any { return a; }\nconsole.log(parallel(1));"}},
		{"an exported async parallel", map[string]string{"main.pts": "export async function parallel<T>(tasks: (() => Promise<T>)[]): Promise<T[]> { return Promise.all(tasks.map((t) => t())); }\nconsole.log(await parallel([async () => 1]));"}},
		{"export import parallel", map[string]string{"main.pts": "namespace Lib { export const run = (n: number) => n; }\nexport import parallel = Lib.run;\nconsole.log(parallel(3));"}},
		{"export type int", map[string]string{"main.pts": "export type int = number;\nconst n: int = 1;\nconsole.log(n);"}},
		{"export interface u8", map[string]string{"main.pts": "export interface u8 { v: number }\nconst b: u8 = { v: 1 };\nconsole.log(b.v);"}},
		{"a namespace's exported parallel", map[string]string{"main.pts": "namespace N { export const parallel = 1; console.log(parallel); }"}},
		{"a namespace's exported int", map[string]string{"main.pts": "namespace N { export type int = number; export const x: int = 1; }\nconsole.log(N.x);"}},
		{"an imported type int", map[string]string{
			"main.pts": "import type { int } from \"./t.pts\";\nimport { one } from \"./t.pts\";\nconst n: int = one;\nconsole.log(n);",
			"t.pts":    "export type int = number;\nexport const one: int = 1;",
		}},
		{"an enum member par", map[string]string{"main.pts": "enum Score { birdie, par, bogey }\nconsole.log(Score.par);"}},
		{"a string-literal key par", map[string]string{"main.pts": "const o = { \"par\": 1 };\nconsole.log(o.par);"}},
		{"a string-literal class property par", map[string]string{"main.pts": "class A { \"par\" = 1; }\nconsole.log(new A().par);"}},
		{"a string-literal method par", map[string]string{"main.pts": "class G { 'par'(): number { return 4; } }\nconsole.log(new G().par());"}},
		{"a string-literal interface property par", map[string]string{"main.pts": "interface Hole { \"par\": number }\nconst h: Hole = JSON.parse('{\"par\":4}');\nconsole.log(h.par);"}},
		{"a computed key par", map[string]string{"main.pts": "const o = { [\"par\"]: 1 };\nconsole.log(o.par);"}},
		{"a namespace's function par", map[string]string{"main.pts": "namespace golf { export function par(h: number) { return h; } }\nconsole.log(golf.par(3));"}},
		{"a namespace import's par", map[string]string{
			"main.pts": "import * as golf from \"./golf.pts\";\nconsole.log(golf.par);",
			"golf.pts": "export const par = 72;",
		}},
		{"par read through any", map[string]string{"main.pts": "const hole = JSON.parse('{\"par\": 4}');\nconsole.log(hole.par, hole[\"par\"]);"}},
		{"par read from a record", map[string]string{"main.pts": "const m: Record<string, number> = {};\nm[\"par\"] = 4;\nconsole.log(m.par);"}},
		{"a catch variable parallel", map[string]string{"main.pts": "try { throw 1; } catch (parallel) { console.log(parallel); }"}},
		{"a named function expression parallel", map[string]string{"main.pts": "const f = function parallel(n: number): number { return n ? parallel(n - 1) : 0; };\nconsole.log(f(2));"}},
		{"a named class expression parallel", map[string]string{"main.pts": "const C = class parallel { static make() { return new parallel(); } };\nconsole.log(C.make());"}},
		{"infer int in the true branch", map[string]string{"main.pts": "type E<T> = T extends Array<infer int> ? int : never;\nconst x: E<number[]> = 1;\nconsole.log(x);"}},
		{"a mapped type's int", map[string]string{"main.pts": "type M<K extends string> = { [int in K]: int };\nconst m: M<\"a\"> = { a: \"a\" };\nconsole.log(m.a);"}},
		{"a class's type parameter int", map[string]string{"main.pts": "export class Box<int> { constructor(public v: int) {} }\nconsole.log(new Box(1).v);"}},
		{"a method's type parameter int", map[string]string{"main.pts": "class A { id<int>(x: int): int { return x; } }\nconsole.log(new A().id(1));"}},
		{"int as a value in typeof", map[string]string{"main.pts": "const int = 3;\ntype I = typeof int;\nconst j: I = 3;\nconsole.log(j);"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			features, err := programFeatures("main.pts", test.modules)
			assert.NilError(t, err)
			assert.Assert(t, len(features) == 0, "plain TypeScript taken for ParallelScript: %q", features)
		})
	}
}

// The library's names are found wherever they are the library's (H18 review 1): exported
// as the module's value, in a conditional type's false branch (outside `infer int`'s
// scope), in an interface's heritage, through globalThis and in a type query.
func TestLibraryNamesAreParallelScriptWhereverTheyResolve(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, source string }{
		{"export default parallel", "export default parallel;"},
		{"export = parallel", "export = parallel;"},
		{"int outside infer int's true branch", "type E<T> = T extends Array<infer int> ? int : int;"},
		{"int in an interface's heritage", "interface A extends int {}"},
		{"parallel through globalThis", "const run = globalThis.parallel;"},
		{"parallel in a type query", "type P = typeof parallel;"},
		{"parallel in a class's heritage", "class A extends (parallel as any) {}"},
		{"a function's local type int outside its body", "function f(x: int): int { type int = string; return x; }"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.Assert(t, !isPlainTypeScript(t, test.source), "ParallelScript taken for plain TypeScript:\n%s", test.source)
		})
	}
}

// A module that doesn't parse can't be compared with Node: the check is an error, not a
// skip (H18 review 1).
func TestModulesThatDontParseAreErrors(t *testing.T) {
	t.Parallel()
	_, err := programFeatures("main.pts", map[string]string{"main.pts": "const total = [1, 2, 3].reduce((a, b) => a + b, 0;\nconsole.log(total);"})
	assert.ErrorContains(t, err, "main.pts:1: doesn't parse")
}
