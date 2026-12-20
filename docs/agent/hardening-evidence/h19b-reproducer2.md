# H19b repro2 — no new divergence

Commit `0c93211083` (`fix(lower): copy a tuple after with, toSpliced and toSorted arguments`). Binary `/tmp/pts-h19b-repro2`, `PTS_HOME` the worktree. Node: `node --no-warnings --experimental-transform-types`.

No new divergence. No remaining wrong value in `with`, `toSpliced`, `toSorted`, or `toReversed` that this commit owns. Where PTS disagrees with Node, the `number[]` / element-array column on this commit does the same, or the difference is the locked length model (D-100) / left-out `undefined` (D-099).

## Confirmation (matches Node)

Committed `pts/tests/run/tuple_copying_methods.pts` matches Node byte for byte (PTS exit 0).

These also match Node, tuple column and array column:

- Argument runs once, source order, for `with(index, value)` and `toSpliced(start, deleteCount, items…)`. Index is read before the value (`t.with(t[1], (t[1] = 0, 5))` is `RangeError`, tuple left `[1, 0]`).
- A slot write inside an argument is visible, including an optional element that appears and changes length (`[1]` of `[number, number?]` then `with(-1, (t[1] = 2, 9))` → `[1, 9]`, length 2). Negative index uses the length after the arguments. A receiver call or getter that mutates before the arguments is visible, and the receiver runs once.
- `toSorted`'s comparator runs after the copy. Mutating the tuple during the comparator does not change the sorted values (`[3, 1, 2]` → `1,2,3`). `toSorted(undefined)`, `toSorted(void 0)`, `toSorted()`, and a `((a, b) => number) | undefined` that is `undefined` at run time are the default lexicographic sort (`[1, 10, 2]` → `1,10,2`). The same union holding `(p, q) => p - q` is numeric (`1,2,10`).
- The same mutations on `number[]` match Node.
- Generic `T extends [number, number]`, an instantiated `[T, T]`, a union `[number, number] | [number, number, number]`, a readonly tuple (alias write), a rest tuple `[number, ...number[]]`, and a method `this.t.with(...)` all see the argument write (`5|9` and tuple `1,9`).
- Present `undefined` (`[1, undefined]` of `[number, number?]`) stays length 2. A left-out optional stays length 1. `indexOf(undefined)` / `includes` / `forEach` agree. Optional `boolean` and `string`, and an empty `[number?]`, agree (empty `with(0, 1)` is `RangeError`).
- Object identity is kept by all four methods (`toReversed` / `toSorted` / `toSpliced` / `with`), including an optional object element. `-0` survives `toReversed` and `toSpliced`.
- Bounds: fractional / `NaN` / `-0` indexes, `±Infinity` / `1e20` splice, out-of-range `with` message `Invalid index : …`. Default sort of negatives, non-finites, bools, strings, `null`, mixed `number|string`, nested tuples. Comparator `0` and `NaN` keep order. A chain `toSorted().with().toSpliced()` matches.

## Seen, not reported

Tuple column equals the array column, and both differ from Node:

- Default-sort and `toSorted(compare)` call patterns. `during-pairs` on `[3, 1, 4, 2]` logs `3<1;4<2;1<2;3<2;3<4;` here and `1<3;4<1;4<3;2<3;2<1;` in Node. Values are `1,2,3,4` either way. A comparator that always returns `Infinity` reverses here (`4,3,2,1`) and leaves Node at `1,2,3,4`. `compare_sort` is outside this commit; both receivers use it.
- `toString` during default sort runs 6 times here and 9 in Node. Order agrees (`b1,b2,b2`). `valueOf` is not used (`sa,sb` agrees).
- Checked conversions, not `ToNumber`: an object index, `void 0 as any`, and a string index throw `TypeError: Expected number, got …` on both receivers. Node coerces (`valueOf` → index `-1`, `void 0` → 0, `"1"` → 1). A comparator whose result is the string `"1"` throws `Expected number, got string` on both; Node coerces it.
- `toSorted(null as any)` throws `TypeError` on both (message text differs from Node's "must be either a function or undefined"). `toSorted(undefined as any)` is the default sort on both, matching Node.

Locked / pre-existing, not treated as this commit:

- D-100 gap: `t[2] = 3` on `[1]` of `[number, number?, number?]` leaves length 1 (`t[2]` is still 3). `toReversed` copies that length (`1`), not Node's holey length 3. The method follows `pts_tuple_length`.
- D-099 explicit `undefined` deleteCount / `lastIndexOf` fromIndex, `slice` / `flat` still copying with the receiver, literal holes, and `flatMap` of `string[]|number[]` were not re-opened.
- Extra arguments of `with` / `toSorted` / `toReversed` are not in the lib signatures, and the lowering only lowers the declared parameters (tuple and array). Detaching the method is `PTS1001`. Not a value bug.

## Families

1. `tuple_copying_methods.pts` vs Node.
2. probe1 — order, optional length, bounds, default sort, comparator-during-sort, unions, UTF-16 pair.
3. probe2 — once-only receiver/getter, readonly, rest, present undefined, empty, valueOf/void0/string index, identity JSON, infinity splice, toString/valueOf, 8-element, literal tuples.
4. probe3 — generic constraint, instantiated tuple, union of tuples, defaulted compare, method `this`, rest `toSorted`, readonly reverse after later writes.
5. probe4 — object identity per method, `-0`, always-`Infinity` compare.
