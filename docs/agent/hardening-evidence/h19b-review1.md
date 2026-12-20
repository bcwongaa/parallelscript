# H19b review — 9476944b0c — NOT READY

Verdict: **NOT READY**. Tuple `with` and `toSpliced` snapshot the tuple’s elements before the arguments run. Node reads the elements after the arguments (Array `with` / `toSpliced` Get). Parent `63eaa04969` does not produce these values: each program is `PTS1001: calling t.with / t.toSpliced is not supported yet`. This commit adds those two names to `tupleCopyMethods` and sends them through the existing early copy.

The same early copy is pre-existing for `toSorted` (below). It is not a reason to accept the new methods: they are new wrong output versus Node.

## Finding 1 — regression — tuple `with` / `toSpliced` copy elements before arguments

**Cause.** `arrayMethodCall` lowers the receiver with `arrayObject` before the arguments (`pts/lower/arrays.go:357`). For a tuple, `arrayObject` immediately copies every field into an array (`pts/lower/arrays.go:289-290`, `tupleArray` / `tupleAsArray` in `pts/lower/tuples.go`). `copyingMethodCall` then runs on that array (`pts/lower/array_library.go:374-375` call site, function at `pts/lower/array_library.go:21`).

- `with` puts that copy in the first `ArrayWith` argument, and `arrayCall` evaluates operands left to right (`pts/cgen/arrays.go:29-34`), so the snapshot runs before the index and the value (`pts/lower/array_library.go:36-40`). On an array receiver the copy is inside `pts_array_with`, after the arguments. Probed: an array `with` that assigns `a[1]` in the value matches Node.
- `toSpliced` is written to copy after its arguments (`pts/lower/array_library.go:52-80`: non-constant operands are bound, then `ArrayCopy`). That inner copy is too late. The outer bind is `Bind{receiver, Value: array}` (`array_library.go:80`), and for a tuple `array` is already the field snapshot, so the snapshot still happens before the arguments. D-182 says `toSpliced` evaluates arguments before copying. The array path does. The tuple path does not.

Argument expressions relative to each other are fine (`iv`, `sdx` in `pts/tests/run/tuple_copying_methods.pts`). Unreplaced object identity is fine (same pointer; a property write on that object is visible). What is wrong is which value is in the slot when the method reads it: a primitive write, a slot replacement, or an optional element that appears and changes `length`, all done by an argument, are invisible to the copy. The original tuple is then updated, so the two sides disagree.

`run/tuple_copying_methods.pts` does not catch this. Its `id` helpers only append to a string. The generator’s fixed `with` / `toSpliced` lines do not write a tuple slot in an argument. Not in the generator’s documented shapes; still a wrong value this commit introduces.

Parent overlay (`go build -overlay` of `63eaa04969:pts/lower/tuples.go`, binary `/tmp/pts-h19b-review/pts-parent`): every program below is PTS1001 on `t.with` or `t.toSpliced`. Not the same output.

### Programs (pts at 9476944b0c vs Node)

`/tmp/h19b-review/mut_with.pts`

```
let t: [number, number] = [1, 2];
const r = t.with(0, (t[1] = 9, 5));
console.log("r", r.join("|"));
console.log("t", t.join(","));
```

- pts: `r 5|2` / `t 1,9` (exit 0)
- Node: `r 5|9` / `t 1,9` (exit 0)
- parent: PTS1001 `calling t.with is not supported yet`

`/tmp/h19b-review/mut_tospliced.pts`

```
let t: [number, number] = [1, 2];
const r = t.toSpliced(0, 0, (t[1] = 9, 7));
console.log(r.join("|"), t.join(","));
```

- pts: `7|1|2 1,9`
- Node: `7|1|9 1,9`
- parent: PTS1001 `calling t.toSpliced is not supported yet`

`/tmp/h19b-review/obj_replace.pts` — slot replacement, element identity

```
let t: [{ n: number }, number] = [{ n: 1 }, 2];
const old = t[0];
const r = t.with(1, (t[0] = { n: 9 }, 5));
console.log(JSON.stringify(r), JSON.stringify(t), old.n, t[0] === old);
```

- pts: `[{"n":1},5] [{"n":9},2] 1 false` (result kept the object from before the argument)
- Node: `[{"n":9},5] [{"n":9},2] 1 false`
- parent: PTS1001 `calling t.with is not supported yet`

`/tmp/h19b-review/opt_len.pts` — optional element appears during `toSpliced`

```
let t: [number, number?] = [1];
const r = t.toSpliced(0, 0, (t[1] = 2, 9));
console.log(r.join("|"), t.length, t[0], t[1]);
```

- pts: `9|1 2 1 2` (copy still had length 1)
- Node: `9|1|2 2 1 2`
- parent: PTS1001 `calling t.toSpliced is not supported yet`

`/tmp/h19b-review/with_len.pts` — index is in range only after the argument grows the tuple

```
let t: [number, number?] = [1];
try {
  const r = t.with(1, (t[1] = 2, 9));
  console.log("ok", r.join("|"), t.length, t[0], t[1]);
} catch (e) {
  console.log("bad", (e as Error).name, (e as Error).message, t.length, t[1]);
}
```

- pts: `bad RangeError Invalid index : 1 2 2`
- Node: `ok 1|9 2 1 2`
- parent: PTS1001 `calling t.with is not supported yet`

Control that matched: `let a: number[] = [1, 2]; a.with(0, (a[1] = 9, 5))` and `a.toSpliced(0, 0, (a[1] = 9, 7))` both print `5|2`/`7|1|9` with the array left as `1,9`, same as Node. The array copy really is after the arguments.

## Pre-existing, not this commit — do not treat as the H19b regression

### `toSorted` on a tuple has the same early snapshot

`/tmp/h19b-review/tosorted_arg.pts`

```
let t: [number, number] = [10, 2];
const r = t.toSorted((t[0] = 1, (x: number, y: number) => x - y));
console.log(r.join("|"), t.join(","));
let a: number[] = [10, 2];
const q = a.toSorted((a[0] = 1, (x: number, y: number) => x - y));
console.log(q.join("|"), a.join(","));
```

- pts and parent: `2|10 1,2` then `1|2 1,2`
- Node: `1|2 1,2` then `1|2 1,2`

`toSorted` was already in `tupleCopyMethods` on `63eaa04969`. The array line matches. Outside the generator: the generator’s tuple `toSorted()` has no argument, and its array comparator does not assign a tuple slot. `sort_num` (`[10, 2, 1].toSorted()` → `1,10,2`, string order) matched Node. Later task, same `arrayObject` copy. A fix that only special-cases `with` / `toSpliced` after the arguments would leave this.

### `join` of a null separator held as `any`

`/tmp/h19b-review/join_any_null.pts`

```
const sep: any = null;
console.log([1, 2].join(sep));
console.log(["a", null, "b"].join(","));
const t: [string, number, string | null] = ["a", 2, null];
console.log(t.join(sep));
```

- pts and parent: `Uncaught TypeError: Expected string, got null` at the first `join` (exit 1)
- Node: `1null2` / `a,,b` / `anull2null` (exit 0)

Join lowering is unchanged. Null **elements** match (`["a", 2, null].join(",")` → `"a,2,"`, and `(string | null)[]`). A `string | undefined` separator uses the default comma and matches (`sep_undef`: `j()`, `j(undefined)`, `["a","b"].join(undefined)`). Not in the generator (separators there are `","`, `"-"`, or omitted). Later task.

## Still refused, and not in the generator

- Literal hole `/tmp/h19b-review/hole.pts`: `PTS1001: arrays with holes are not supported yet`. Node prints the hole. No hole in `arrayBuiltinLines` / `randomArrayLine`.
- `xs.flatMap<number[]>((x) => [x])` (`flatmap_annotated.pts`): PTS1001, D-180, callback returns `number[]` which the result type treats as not spread. The generator’s flatMap is `x => [x, x]` on `(string | number)[]`.
- An unannotated callback annotated to return `string[] | number[]` on `(string | number)[]` is TS2322 from tsc (`flatmap_refused.pts`), not a PTS runtime. Not a defect.
- `xs.flatMap<string | number>((x): string[] | number[] => ...)` typechecks and matches Node (`1|1|a|2|2`). Elements of both arrays are assignable to `string | number`, so D-180 does not refuse it. Not a defect.

## Probes that matched Node

- Official `pts/tests/run/tuple_copying_methods.pts` stdout, including `RangeError Invalid index : 3`, JoinHint `toString` `"S"`, optional length 1, negative `with` on a full optional tuple, negative `toSpliced`, and `id` label order `iv` / `sdx`.
- Optional short tuple: `["a"]` as `[string, number?]`, `with(-1)` → `b`, `with(-2)` and `with(1)` are `RangeError Invalid index : -2` / `: 1`, full `[string, number?]` `with(-1)` and `with(-2)` (`opt_neg`).
- `toSpliced` grow (`1|7|8|10|2`), shrink, negative start, start past the end, deleteCount 0, one argument (delete to the end), negative deleteCount, deleteCount past the end, original tuple unchanged (`splice_ok`). `toSpliced()` with no arguments is TS2555 on both sides (tsc), not a runtime miss. Node’s transform runs it only because it does not typecheck.
- Element identity when the slot is not replaced: `[Box, Box].with` / `toSpliced` keep `===` for the unreplaced `Box` (`identity`). A property write `t[0].n = 9` inside `with`’s value is visible and `r[0] === t[0]` (`prop_ok`).
- JoinHint subclass overriding `toString` to `"SUB"`, and a subclass that only overrides `valueOf`, on an array and on a tuple `join` / `with` / `toSpliced` (`subclass`).
- `string[] | number[]`: `slice`, `toReversed`, `at`, `length`, `join`, `toSpliced(1, 1)`, `toSorted` for `["b","a","c"]` and `[10,2,1]` (`unions3`). `with(0, x[0])` is TS2345 (`never`); not a runtime miss. Indexing a union of arrays was not probed.
- `string | string[]`: `slice`, `indexOf` / `includes` with and without fromIndex, `at`, including `""` and `" a "` (`unions3`).
- `string | number[]`: `slice`, `at`, `length`, including `""` (`unions3`).
- String-literal union `"ab" | "cd" | " a " | ""`: trim, pad, charAt, charCodeAt, indexOf/includes fromIndex, padEnd, repeat, concat, split, replace, replaceAll, toUpperCase (`lits3`).
- `number | undefined` / `string | undefined` arguments: `slice(i, 3)` and `join(sep)` when the value is undefined or `"-"` (`sep_undef`, the lines before the null cast).
- fromIndex on `(string | number)[]` and on a tuple: negative, past the end, `lastIndexOf` (`from_index`).
- `reduce` / `reduceRight` with no initial value on number tuples, including a one-element tuple; `flat` of `[string, number[]]` and of `[string, [number, number]]` at depth 0, 1 and 2; `join` of a `(string | number | undefined)[]` (`reduce_flat2`).
- Null elements: tuple `[string, number, string | null]` `join` / `includes` / `indexOf` / `at`, and `(string | null)[]` join with `","` (`join_null_tuple` first line; the null-separator cast on the next line is the pre-existing `any` case above).
- Number-tuple default sort `[10, 2, 1].toSorted()` is the string order `1,10,2`, and `toReversed` leaves the tuple unchanged (`sort_num`).

## Harness

`TestGeneratedBuiltinsMatchNode` fails a compiler error, a signal, and a stdout or exit mismatch, and shrinks to one line. A skip is not a success. Holes and the refused `flatMap<number[]>` form are absent from `builtin_fuzz_test.go`. The harness would not have caught finding 1: none of its lines assign a tuple element inside an argument.
