# H19b reproducer — 9476944b0c vs Node

Compiler under test: `/tmp/pts-h19b-repro` built from worktree HEAD `9476944b0c` (`PTS_HOME` = `/home/bryan/projects/parallelscript/.claude/worktrees/agent-a476320ddcf0d62b4`). Node: `v24.21.0`, `node --no-warnings --experimental-transform-types` on a `.mts` copy. Probes live only under `/tmp/h19b-repro`. The worktree source was not modified and nothing was committed.

Parent `63eaa04969` was not checked out. `9476944b0c` changes one compiler file, `pts/lower/tuples.go` (the `tupleCopyMethods` allowlist). Parent results are from `/tmp/pts-h19b-parent`, built with `go build -overlay` replacing that file with the parent text (`toSpliced` and `with` removed). Runtime is unchanged by the commit, so the same `PTS_HOME` was used. The full test suite was not run. One `pts run` at a time.

## RED (allowlist)

```pts
const t: [string, number] = ["a", 1];
console.log(t.with(0, "b").join("|"));
```

- This commit: stdout `b|1\n`, stderr empty, exit 0. Node: the same. MATCH.
- Parent: stdout empty, exit 1, stderr `/tmp/h19b-repro/s-red.pts:2:13 - error PTS1001: calling `t.with` is not supported yet`. Confirmed.

## Divergences

Five root causes. Every program below is accepted by this commit's checker except the two PTS1001 cases, which are `PTS1001` (not a `TS` error). Node runs all of them. Stderr is empty on both sides unless written. Every stdout below ends in one `\n`.

### 1. Typed `lastIndexOf(..., undefined)` searches from the end

`arrayOperands` treats the identifier `undefined` as the left-out default. `lastIndexOf`'s fromIndex default is `+Infinity` (omitted means "from the end"). JS `ToIntegerOrInfinity(undefined)` is `0`, so only index 0 is examined. A `number | undefined` value takes the same default via `orLeftOut`. Omitted fromIndex matches Node (control). `indexOf` / `includes` defaults are `NaN` (0) and matched.

Smallest (union array). Pre-existing: parent stdout is the same `3`.

```pts
const a: (string | number)[] = ["x", "a", "b", "a"];
console.log(a.lastIndexOf("a", undefined));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts (this commit and parent) | `3` | empty | 0 |
| node | `-1` | empty | 0 |

Same wrong `3` vs Node `-1`, also pre-existing, for:

```pts
function id(n: number | undefined): number | undefined { return n; }
const a: (string | number)[] = ["x", "a", "b", "a"];
console.log(a.lastIndexOf("a", id(undefined)));
```

```pts
const t: [string, string, string, string] = ["x", "a", "b", "a"];
console.log(t.lastIndexOf("a", undefined));
```

```pts
const t: [string, ...number[]] = ["a", 1, 2, 1];
console.log(t.lastIndexOf(1, undefined));
```

Rest tuple: pts `3`, node `-1` (parent also `3`). Readonly receiver, from p2, same bug, pre-existing path: `readonly (string | number)[]` `["x","a","b","a"].lastIndexOf("a", undefined)` is pts `3`, node `-1` (the omitted call beside it is `3` on both).

Not this bug: `string | string[]` and `string[] | number[]` go through the dynamic method, which uses `argc` and `ToNumber`. p2 `ss(["a","bb","c","a"]).lastIndexOf("a", undefined)` is `0` on both. String `lastIndexOf` on a literal union is `0` on both (`"ab".lastIndexOf("a", undefined)`).

### 2. Typed `toSpliced` / `splice` deleteCount `undefined` deletes to the end

Same left-out map: deleteCount's default is `+Infinity` (omitted means "through the end"). JS `ToIntegerOrInfinity(undefined)` is `0`, so nothing is deleted. Omitted deleteCount matches Node. `toSpliced(start, id(0))` matches Node.

Smallest (union array). Pre-existing: parent stdout is the same `x`.

```pts
const a: (string | number)[] = ["x", "a", "b", "a"];
console.log(a.toSpliced(1, undefined).join("|"));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts (this commit and parent) | `x` | empty | 0 |
| node | `x\|a\|b\|a` | empty | 0 |

`id(undefined)` instead of the identifier, same outputs, parent the same (pre-existing).

Mutating `splice` is the same lowering. Pre-existing (parent stdout matches this commit).

```pts
const a: (string | number)[] = ["x", "a", "b", "a"];
console.log(JSON.stringify(a.splice(1, undefined).join("|")), a.join("|"));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts (this commit and parent) | `"a\|b\|a" x` | empty | 0 |
| node | `"" x\|a\|b\|a` | empty | 0 |

On a tuple, `toSpliced` is new in this commit. Parent does not produce the wrong value; it refuses the call.

```pts
const t: [string, string, string, string] = ["x", "a", "b", "a"];
console.log(t.toSpliced(1, undefined).join("|"));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts this commit | `x` | empty | 0 |
| node | `x\|a\|b\|a` | empty | 0 |
| parent | empty | `s-spl-tup.pts:2:13 - error PTS1001: calling `t.toSpliced` is not supported yet` | 1 |

Optional tuple, also introduced (parent: same PTS1001 `calling `t.toSpliced`` at `s-spl-opt.pts:2:28`):

```pts
const t: [string, number?] = ["a", 2];
console.log(JSON.stringify(t.toSpliced(0, undefined).join("|")));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts this commit | `""` | empty | 0 |
| node | `"a\|2"` | empty | 0 |

Readonly array, same as the plain array (p2): `readonly (string | number)[].toSpliced(1, undefined).join("|")` is pts `x`, node `x|a|b|a`. Pre-existing path.

Not this bug: `string[] | number[]` is dynamic. p2 `toSpliced(1, undefined)` kept every element on both sides (`b|a|c|a` and `10|2|1|10`).

### 3. A narrowed `number | undefined` binding is PTS1001, not `0`

`const from: number | undefined = undefined` is narrowed to `undefined`. That is not the identifier `undefined` and not a two-member union, so `orLeftOut` does not apply and `convert` to `number` refuses. tsc accepts the call (`fromIndex?: number`, `deleteCount?: number`). Pre-existing: parent stderr is the same PTS1001.

```pts
const a: (string | number)[] = ["x", "a", "b", "a"];
const from: number | undefined = undefined;
console.log(a.lastIndexOf("a", from));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts (this commit and parent) | empty | `s-last-narrow.pts:3:32 - error PTS1001: converting undefined to number is not supported yet` | 1 |
| node | `-1` | empty | 0 |

```pts
const a: (string | number)[] = ["x", "a", "b", "a"];
const del: number | undefined = undefined;
console.log(a.toSpliced(1, del).join("|"));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts (this commit and parent) | empty | `s-spl-narrow.pts:3:28 - error PTS1001: converting undefined to number is not supported yet` | 1 |
| node | `x\|a\|b\|a` | empty | 0 |

Passing the binding through a function (finding 1 and 2, `id`) avoids the refusal and returns the wrong value instead. No PTS9001.

### 4. Tuple methods snapshot the receiver before arguments

`arrayObject` calls `tupleArray` while lowering the receiver, so the copy exists before arguments run. JS evaluates the arguments, then the method reads the object. An argument that assigns a kept element is invisible to the method. A real array does not do this: p2 `number[].with(1, poke(a))` is `9|3` and the array is `9|2` on both sides, and `toSpliced` on an array copies after the arguments are bound.

`with` is new. Parent refuses instead of printing the wrong line.

```pts
function poke(t: [number, number]): number {
  t[0] = 9;
  return 3;
}
const t: [number, number] = [1, 2];
console.log(t.with(1, poke(t)).join("|"));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts this commit | `1\|3` | empty | 0 |
| node | `9\|3` | empty | 0 |
| parent | empty | `s-with.pts:6:13 - error PTS1001: calling `t.with` is not supported yet` | 1 |

`toSpliced` is new. Same snapshot (the later array copy is of that snapshot).

```pts
function poke(t: [number, number]): number {
  t[0] = 9;
  return 3;
}
const t: [number, number] = [1, 2];
console.log(t.toSpliced(1, 1, poke(t)).join("|"));
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts this commit | `1\|3` | empty | 0 |
| node | `9\|3` | empty | 0 |
| parent | empty | `s-tspl.pts:6:13 - error PTS1001: calling `t.toSpliced` is not supported yet` | 1 |

Already on the allowlist, so parent prints the same wrong line (pre-existing):

```pts
function poke(t: [number, number]): number {
  t[0] = 9;
  return 3;
}
const t: [number, number] = [1, 2];
console.log(t.slice(0, poke(t)).join("|"));
```

pts and parent `1|2`, node `9|2`. Exits 0, stderr empty.

```pts
function poke(t: [number, number]): (a: number, b: number) => number {
  t[0] = 9;
  return (a, b) => a - b;
}
const t: [number, number] = [2, 1];
console.log(t.toSorted(poke(t)).join("|"));
```

pts and parent `1|2`, node `1|9`.

```pts
function poke(t: [number, number[]]): number {
  t[0] = 9;
  return 1;
}
const t: [number, number[]] = [1, [2]];
console.log(t.flat(poke(t)).join("|"));
```

pts and parent `1|2`, node `9|2`.

`with(NaN)`, `with(0.9)`, `with(-1.2)`, and `with(Infinity)` on `[number, number]` matched Node in p1, including the message `RangeError Invalid index : Infinity`.

### 5. Spreading a pure optional tuple keeps the absent slots

A pure tuple (a const, or `as`) is spread by listing every field, including optional fields that were left out. Those come out as `undefined` elements. Node's iterator stops at the tuple's length. A call is not pure: it goes through `tupleArray`, which sets the array length, and matches. `concat` matches for the same reason. `for…of` matches. This commit does not touch spread; parent stdout is the same `1`.

Smallest:

```pts
const t: [number?] = [];
console.log([...t].length);
```

| | stdout | stderr | exit |
|---|---|---|---|
| pts (this commit and parent) | `1` | empty | 0 |
| node | `0` | empty | 0 |

The extra element is `undefined` (`JSON.stringify` prints it as `null`). Same pre-existing miss, from p3b, exit 0 and empty stderr on both:

| source | pts | node |
|---|---|---|
| `[...t]` for `[string, number?] = ["a"]` | length 2, `["a",null]` | length 1, `["a"]` |
| `[...(["a"] as [string, number?])]` | length 2, `["a",null]` | length 1, `["a"]` |
| `[string, number?, boolean?] = ["a"]` | length 3, `["a",null,null]` | length 1, `["a"]` |
| `[string, number?, boolean?] = ["a", 2]` | length 3, `["a",2,null]` | length 2, `["a",2]` |
| `[number?, number?] = [1]` | length 2, `[1,null]` | length 1, `[1]` |
| `[...id(t)]` where `id` returns the tuple | length 1, `["a"]` | same |
| `t.concat()` / `t.concat(["z"])` | length 1, `a\|z` | same |
| `[string, number?] = ["a", 2]` (optional present) | length 2, `["a",2]` | same |

## What matched

p1: 21 lines, 11 matched Node (omitted fromIndex, omitted deleteCount, `id(2)`, `id(0)`, tuple omitted forms, `with` of NaN / 0.9 / -1.2 / Infinity). p2: 57 lines, 54 matched. The 13 mismatches are the bugs above. Both sweeps: exit 0, empty stderr, except where noted.

Matched on purpose, all exit 0 and empty stderr:

- Default sort of `(string | number | undefined)[]` (`undefined` sorts last: `a|z|<u>`), `toSorted(undefined)`, and a `number | undefined` comparefn.
- `indexOf(NaN)` `-1`, `includes(NaN)` `true`, `lastIndexOf(NaN)` `-1`, `includes(undefined)` `true`, `indexOf(1, undefined)` `1`.
- `flat` / `flat(0)` / `flat(2)` / `flat(undefined)` / `flat(id(undefined))` / `flat(id(0))` / `flat(id(1))` on `(string | number[])[]` and on `(number | number[])[][]`.
- Tuple `flat` and `flat(0)`: `[[number, number], number]` → `1|2|3` and `1,2|3`; `[number[], [number, number]]` → `1|2|3` and `[1]|[2|3]`.
- Optional `[string, number?, boolean?]` length, `with`, `toSpliced(0, 0, "z")`, `toSorted`, `with(-1, false)`, `toSpliced(-1, 1)`, `join`. No undefined deleteCount and no assignment inside an argument.
- `readonly [string, number]` `with(0, "b")`, `toSpliced(1, 0, 9)`, original unchanged.
- `string[] | number[]`: `toSorted` (numbers lexicographic `1|10|10|2`), `toSpliced(1)`, `toSpliced(1, undefined)`, `toSpliced(1, 0)`, `join(undefined)`, `toString`, `concat()`, `slice(-2)`, `slice(undefined, 2)`, `flat`. Both a string array and a number array.
- `string | string[]`: `slice(-3, -1)`, `at(-1)`, `at(99)`, `indexOf("")`, `includes("")`, `lastIndexOf("")`, `lastIndexOf("a", undefined)`, `indexOf("a", undefined)`, `concat("z")`, `toString`. Both `"abca"` and `["a","bb","c","a"]`.
- `string | number[]`: `slice(-2)`, `at(-1)`, `at(99)`, `toString`, `join(undefined)`. Both `"abcd"` and `[10, 2, 1]`.
- Literal union `"ab" | "cd" | ""`: `lastIndexOf("a", undefined)`, `slice(id(undefined), 1)`, `endsWith("b", undefined)`, `split("a", id(undefined))`, `padStart(5, undefined)`, `padEnd(5, undefined)`, `replace` `$&`, `replaceAll("")`, `padStart(4, "")`. `"a,b,c" | "ab"` `split(",", undefined)` is `["a","b","c"]`.
- `splice(1)` with the deleteCount omitted, on `(string | number)[]`.
- p3, besides the spread length: explicit `undefined` in an optional slot stays a real element (`["a", undefined]` has length 2, `indexOf(undefined)` 1, `includes` true); a missing slot does not (`indexOf` -1, `includes` false, `at(1)` undefined, `map` length 1, `for…of` one element). `with(1, 5)` on a length-1 `[string, number?]` is `RangeError Invalid index : 1` on both. `toSpliced(1, 0, "z")` and `toSpliced(2, 0, "z")` are `a|z`. Empty `[number?]` has length 0 and `reduce` / `reduceRight` throw `TypeError`; a one-element `[undefined]` reduce returns `undefined`. `flatMap` returning a string keeps it whole (`ab|1`); returning `[number, number]` spreads (`1|2|2|3`); returning a number keeps it (`1|2`). `toSpliced(1, -1)` and `toSpliced(1, NaN)` delete nothing. `lastIndexOf("a", NaN)` is `-1`.

Not reported, as directed: a literal hole stays PTS1001; a `flatMap` callback whose return is `string[] | number[]` stays the existing refusal. Neither was probed as a finding. No hang, no crash, no PTS9001.
