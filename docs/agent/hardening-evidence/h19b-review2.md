# H19b delta review 2

**Verdict: READY**

- Commit: `0c93211083` (`fix(lower): copy a tuple after with, toSpliced and toSorted arguments`)
- Parent: `9476944b0c`
- Binary: `/tmp/pts-h19b-review2` built from this worktree (`go build -o /tmp/pts-h19b-review2 ./cmd/pts`, exit 0)
- Runtime: `PTS_HOME` = this worktree. Probes in `/tmp/h19b-review2`. Node: `node --no-warnings --experimental-transform-types` on `.mts` copies.
- No wrong value or crash introduced by this commit was found. The required RED is fixed.

## What the delta does

`arrayMethodCall` (`pts/lower/arrays.go` around 357–376) no longer snapshots a tuple inside `arrayObject` for `with`, `toSpliced`, `toSorted`, and `toReversed`. `tupleCopyingMethodCall` (`pts/lower/array_library.go` 24–55) binds the receiver expression, lowers the arguments into binds that run next, then reads the elements (`tupleArray` on that binding). `toSorted`'s comparator is evaluated as an argument before that read; `arraySortSteps(..., false)` sorts the fresh snapshot in place, so the comparator runs after the copy (`tupleToSorted`, lines 60–75, via `sortWithExpr`).

Arrays do not take that path. `with` is still `ArrayCall` arguments left to right (reference, then index, then value, then `pts_array_with`, which copies). `toSpliced` / `toSorted` still bind the array reference, then the arguments, then copy. `sortWith` was split into `sortWithExpr` without changing that order (parent body moved verbatim).

## Required cases (verified)

PTS and Node agreed on every required program.

| Case | PTS | Node |
|---|---|---|
| `t.with(0, (t[1] = 9, 5))` on `[1, 2]` | `5\|9` and `1,9` | same |
| `t.toSpliced(0, 0, (t[1] = 9, 7))` | `7\|1\|9` and `1,9` | same |
| optional `[number, number?] = [1]`, `toSpliced(0, 0, (t[1] = 2, 9))` | `9\|1\|2`, length 2, elements 1 and 2 | same |
| optional `with(1, (t[1] = 2, 9))` | `1\|9`, length 2 (not RangeError) | same |
| `toSorted((t[0] = 1, (x, y) => x - y))` on `[10, 2]` | `1\|2` and `1,2` | same |
| comparator assigns `t[0] = 9` during sort of `[1, 3]` | sorted `1\|3`, tuple `9,3`, calls `1` | same |
| `take()` sets `t[1] = 4` and returns `t`, then `.with(0, (t[1] = 9, 5))` | `5\|9` and `1,9` | same |
| `number[]` `with` / `toSpliced` assigning in an argument | `5\|9` / `1,9` then `7\|1\|8` / `1,8` | same |

`pts/tests/run/tuple_copying_methods.pts` on this binary printed every `// expect:` line, including those, and exited 0.

Array reference-before-arguments was probed separately (not only a bare local):

- `takeA()` sets `a[1] = 4` and returns `a`, then `.with(0, (a[1] = 9, 5))` → PTS and Node `5|9` and `1,9`.
- `take()` sets `a[1] = 4` then `.toSpliced(0, 0, (a[1] = 9, 7))` → both `7|1|9` and `1,9`.
- `take()` rebinds `a = [7, 8]` and returns it, then `.with(0, (a[1] = 9, 5))` → both `5|9` and `7,9`.
- `take()` sets `a[1] = 4` on `[10, 2]`, then `.toSorted((a[0] = 1, cmp))` → both `1|4` and `1,4`.
- `a.with(throw, (a[1] = 9, 5))` → both throw before the assignment; array stays `1,2`.

So the array path was not reordered.

## Other order probes (this commit, matched Node)

All of these matched Node on this binary. Programs are in `/tmp/h19b-review2/probe.pts` and `edge.pts`.

- Argument order and throws: index side effect then value; index throw skips the value (`throwidx x` and tuple `1,2`); value throw after index mutation (`throwval y` and `3,2`); later `toSpliced` item throw after an earlier item (`throwitem z` and `4,2`). `toSpliced` items run left to right (`s` log `ab`, result `8|3|4|2`).
- Receiver is captured, not re-read: `t.with(0, (t = [7, 8], 5))` → `5|2` and variable `7,8`. A function that returns a new tuple `[t[0], t[1]]` then `.with(0, (t[1] = 9, 5))` → `5|2` and `t` `1,9`. Receiver function runs once (`once` count 1).
- `take().toSpliced(...)` and `take().toSorted((t[0] = 1, cmp))` see both the receiver write and the argument write (`7|1|9`, `1|4`).
- Nested `t.with(0, t.toSpliced(0, 0, (t[1] = 9, 4))[0])` → `4|9` and `1,9`.
- Optional length and negative indexes: `with(-1, (t[2] = 3, 9))` on `[1, 2]` of `[number, number?, number?]` → `1|2|9` length 3. `toSpliced(-1, (t[1] = 2, t[2] = 3, 0), 9)` on `[1]` → `1|2|9|3`. `with(-2, ...)` → `5|9`. `with(-3, 5)` → RangeError. `with(1.9, ...)` and `with(-1.2, 9)` truncate toward zero like Node (`8|9|3`, `1|2|9`). `with(NaN, ...)` is index 0 (`5|9`).
- `toSorted()` / `toSorted(undefined)` / a `undefined`-typed variable on `[1, 10, 2]` → `1,10,2` (string order, tuple unchanged). A `((a, b) => number) | undefined` comparator that assigns before returning the function → `1|2`. `toSorted(null as any)` → `TypeError` (no crash).
- One-element `toSorted` does not call the comparator (count 0), same as Node.
- `readonly [number, number]`: `with` / `toReversed` / `toSorted` → `5|2`, `2|1`, `1,2`, original unchanged.
- Empty tuple `[]`: `toReversed` / `toSorted` / `toSpliced(0, 0)` are `[]`; `with(0, ...)` is RangeError.
- A tuple parameter: `function w(t: [number, number]) { return t.with(0, (t[1] = 9, 5)).join("|"); }` → `5|9` and `1,9`.
- Rest tuple `[number, ...number[]]` (already an array): `with` / `toSpliced` / `toSorted` see argument writes (`5|9`, `7|3|9`, `1|2`).
- Definite `t?.with(0, (t[1] = 9, 5))` and a `[number, number] | undefined` box holding the same tuple → `5|9` and `1,9`.
- Object replacement: `t.with(1, (t[0] = { n: 9 }, 5))` → `[{"n":9},5]`, tuple `[{"n":9},2]`, old object `n` is 1, identity false.
- Committed fuzz shape `toSpliced` then `toSorted` in one `console.log` on `[10, 2]` → `7|10|9 1|9 1,9`.
- `toReversed` after `(t[0] = 9, t)` → `2|9` and `9,2`. String tuple default `toSorted` → `a|b`, original `b,a`.
- Optional `[1, 2].toSpliced(1, 1)` → `1`, original length 2.

`during` on three elements `[3, 1, 2]` sorted numerically is `1|2|3` with **3** comparator calls here and **4** in Node. That count comes from `compare_sort` in `pts/runtime/src/array.c` (unchanged in this diff). Tuple `toSorted` still ends in `pts_array_sort_with` on the copied elements, which is what the parent’s `copy=true` path called as well. Values match. Not a delta finding. The committed test’s two-element count is 1, which matches Node.

## Out of scope (parent does the same; not findings)

**`slice` and `flat` still copy with the receiver.** Confirmed on this commit:

```
let t: [number, number] = [1, 2];
t.slice((t[1] = 9, 0), 2)  → PTS 1|2  and 1,9    Node 1|9 and 1,9
t.flat((t[0] = 9, 1))      → PTS 1|2  and 9,2    Node 9|2 and 9,2
```

`slice` is not in `copyingMethods`. The new switch does not apply. `arrayObject` still calls `tupleArray` while lowering the receiver, and that snapshot is the first `ArrayCall` operand, before the arguments. That is the parent’s lowering; this diff does not change it. Same for `flat`.

**Literal holes** still fail: `/tmp/h19b-review2/hole.pts` → `PTS1001: arrays with holes are not supported yet` (exit 1). The hole check in `pts/lower/arrays.go` is outside this diff.

**D-099** (explicit `undefined` deleteCount / fromIndex is the left-out value) was not treated as a defect. Node’s `toSpliced(1, undefined)` keeps every element; that difference is the excluded one. Omitted `toSpliced()` / `toSpliced(1)` were not re-litigated.

## Checked and not a Node bug in this delta

An `any` index whose `valueOf` grows an optional tuple or an array throws `TypeError: Expected number, got Object` **without** calling `valueOf` (tuple stays `[1]`, array stays `[1]`). Node calls `valueOf` inside `ToIntegerOrInfinity` and then throws `RangeError` (`vof-with`, array ends `[1, 2]`). The same `TypeError` happens for `number[]` `with` on this commit (`vof-arr`), so tuples match the existing array conversion, not a new tuple-only failure. No mutation is visible either way, including if the parent still snapshotted first and then converted the argument.

## Test quality (not blocking)

`pts/tests/run/tuple_copying_methods.pts` locks the RED: argument writes visible to `with` / `toSpliced` / `toSorted`, optional length so `with(1, ...)` is not a RangeError, comparator writes not visible in the sorted copy (and the call count matches Node for two elements), receiver-before-argument for a tuple, and array argument writes on a bare local. The new fuzz lines in `arrayBuiltinLines` cover the `with` write and the combined `toSpliced` / `toSorted` write. Expectations checked against Node above are right, including default string sort `1,10,2`.

Coverage gap, behavior already correct in the probes: the committed test never gives an **array** receiver a side effect before the arguments (`take().with` / `take().toSpliced` / `take().toSorted`). A bare local `a.with(0, (a[1] = 9, 5))` still passes if the reference and the arguments are swapped, as long as the copy stays inside the method. `toReversed` after a receiver write is also only in the probe, not in the committed test.

## Findings

None. No wrong value or crash that this commit introduces.
