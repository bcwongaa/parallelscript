# H19c review 7: the fixes of review 6 (`a07059f3c8` against `28032947de`)

2026-12-25, the reviewer of review 6, resumed. Its report, as it returned it. What became of each finding is in [h19c.md](h19c.md).

**Verdict: NOT READY.** Two findings need a fix, and both look small. I found no crash, no PTS9001 and no memory-safety problem. No review 6 program that matched Node on 28032947de fails now.

"Old" is 28032947de and "base" is 09c08c2fce, the compiler before H19c. I left out the `isArrayRead` clause of `mayCopyKept` and `changesWhileIterated`, as you asked.

## Must fix

### 1. `isUnchangedConst` copies arrays that a program can tell from the original, so writes are lost silently
**Cause:** `/tmp/h19m/snap2/pts/lower/arrays.go:1813`. This is verified. Old refused these programs with PTS1001. Base printed the same wrong output, so this is C448's kind of bug coming back.

```ts
const rows = [[1, 2], [3]];
const add = (i: number, v: string) => (rows as (number | string)[][])[i].push(v);
add(0, "x"); add(0, "y"); console.log(add(0, "z"));
```
| Node | new | old | base |
|---|---|---|---|
| 5 | 3 | PTS1001 | 3 |

There are three separate holes:
- **Elements that are copied too.** `isArrayRead` accepts `ys[0]`, `for…of`, `forEach`, `slice` and spread, but inner arrays and maps are copied with the outer one. `ys[0].push(…)`, `for (const y of ys) y.push(…)` and `row.set(…)` on a `Map` element all lose the write.
- **The `ReadonlyArray` clause.** It accepts any place, so each call returns a new array:
  - `const none = [new Sub()]; function items(): readonly Base[] { return none; }` gives `items() === items()` false (Node true).
  - A `now !== last` check re-renders 3 times where Node does once.
  - `Map` and `Set` keys differ on each call, and a write through `as Base[]` is lost.
- **A callback's array parameter.** `ys.forEach((y, i, all) => all.push(…))` gives lengths `3 3`, Node `3 4`. `handsToCallback` (`instanceof.go:1575`) already detects this but isn't used here.

**Suggested fix:** require element types that convert without copying, use `handsToCallback`, and drop the `ReadonlyArray` clause or list it as a known difference. Class instances and same-layout objects are fine, since they aren't copied.

The first and third holes also exist in `isReadOnlyArgument`, on all three compilers. That part is older and doesn't block.

### 2. `n++` on a number that a call made undefined now throws
**Cause:** `unionIncrement`, `/tmp/h19m/snap2/pts/lower/lower.go:3733`. `l.narrowed` returns the checked stale read before `toNumber` sees the value. This is the only regression I found that the delta itself brings.

```ts
let n: number | undefined = 1;
const reset = (): void => { n = undefined; };
if (n !== undefined) { reset(); n++; console.log(n); }
```
| Node | new | old | base |
|---|---|---|---|
| NaN | `TypeError: Expected number, got undefined` | NaN | NaN |

- The same happens with an optional field, and after an `await`.
- A stale `null` also throws now. Node gives 1; old and base gave NaN.
- For a `number`, applying `toNumber` to the un-narrowed value would give Node's result each time.
- `n += 1` already threw on all three compilers. If you prefer the two to agree, record it in D-246.

## Should fix: review 6 findings only partly fixed

### 3. Finding 7: a generic's 0 in a const still throws in two forms
Old does the same, but base printed 0.

- **A local that is also loose:**
  ```ts
  function describe<T>(xs: T[], show: (x: T) => string): void {
    const first = xs[0]; const text = first && show(first); console.log(text);
  }
  describe([0, 1], (n) => "n" + n);
  ```
  Node prints 0; new throws `Expected string | undefined, got number`. `bindingType` (`lower.go:895`) returns early for a loose symbol, so the kept 0 has no room, although `keepsFalsy` says it is taken.
- **`??` with an array or object default:** `const t = (v && g(v)) ?? ["d"]` throws `Expected string[], got number`. A string or number default works, and so does passing the expression straight to `console.log`. I didn't find the cause.

### 4. Finding 13: a fraction is still cut to an integer, silently, in three places
All three give the same output on old.

| Program | Node | new | base | Cause |
|---|---|---|---|---|
| `rec["b"] ?? 1.5` for a `Record<string, i32>` (also `rec.b`, and `\|\|`) | 1.5 | 1 | 1 | `records.go:289` doesn't use `numericType` |
| `c ? await wi(3) : 1.5`, where `wi` returns `Promise<i32>` | 1.5 | 1 | 1 | `yield_expressions.go:217`, the same |
| `const p: number \| null = xs[9] ?? await w(2.5)` for an `i32[]` | 2.5 | 2 | RangeError | `yield_expressions.go:350` converts back to `i32` |

The third is new since H19c: a checked error became a wrong number.

## Status of findings 1 to 13

| Finding | Status |
|---|---|
| 2, 3, 5, 9, 10, 11, 12 | Fixed |
| 1 | A safe TypeError, on purpose |
| 4 | Fixed for `number`; a TypeError for `i32`, on purpose |
| 6 | Waiting for your array change |
| 7 | Partly fixed (item 3) |
| 8 | Fixed for read-only use, but too permissive (item 1) |
| 13 | Partly fixed (item 4) |

**The two deliberate choices are right** under D-246 and D-090. Old and base crashed on `?.` with a kept 0, and an `i32` has no NaN; base printed -2147483647 there.

## Tests and the guard
- All five new run tests, and the extended `short_circuit_missing_values_checked.pts`, fail on old and pass on new.
- I ran `short_circuit_results_take_their_context.pts` in 13 parts on old. Eleven fail by themselves; the other two (the plain required callback and the boolean `resolve`) are controls.
- **Missing cases:**
  - a generic local read from an element;
  - `??` with an array default;
  - a stale `n++`;
  - `Record<string, i32>` with a fraction;
  - a conditional with an `await`;
  - nested arrays and identity for `isUnchangedConst`.
- **The `run_test.go` guard is right**, from reading it. An empty `.out` counts as expected output. It runs after the `no-diff` skip, so it can't catch a `no-diff` program without expectations. The only one today is `console_timers.pts`, which `console_test.go` checks.

## Docs
- SPEC §3.12 and D-246 say a const is copied only if it is declared in the function that uses it. `isUnchangedConst` contradicts both.
- D-246's known differences lack the two deliberate TypeErrors, generic falsy values in typed places, and findings 14 and 15.

## Other differences from Node (not blocking)
These don't crash, and none printed Node's output on base.
- **Unset `part!: Part` fields used as values:** `(m.part ?? m.spare) && "z"` prints `z` and `m.part && 1` prints 1; Node prints undefined for both. Other forms throw a TypeError.
- **Default exports:** `export default u && u.age` with a missing `u` throws a TypeError; base printed NaN.
- **Imported kept values:** `A.nm` through a namespace import, and `tags?.length` on an imported `tags`, throw a TypeError.
- **Erased generic function values:** one that keeps a 0 throws a TypeError.

## What I checked
- **Replayed:** all 777 review 6 programs, including the parallel ones, and the multi-module probe.
- **New:** about 350 programs on Node and the new compiler, most of them on old and base too. Contextual generators, `resolve(...)`, parameter callees, chain identity, closures and async frames showed no regression.

**Not checked:** the full suite, a comparison of generated C over the corpus, other targets, sanitizer builds, and the replacement for the kept-array copies.

I changed nothing outside `/tmp/h19m/rev7` and the probe cache in `/tmp/h19cf/cache`, and left no processes running. The disk has 12 GB free. The probes are in `/tmp/h19m/rev7`: the `.cases` files run with `cmp.py -a`, and `num.txt`, `hoist.txt` and `iso.txt` with `runone.py`.
