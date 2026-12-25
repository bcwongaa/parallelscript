# H19c review 11: the delta 41e0bf51a3..24583a5929 (2026-12-25)

**Verdict: NOT READY.** Review 10's finding 1 is only partly fixed. The new rule also refuses ordinary programs that ran correctly on `41e0bf51a3`.

M1 to M3 print the same on old, so by the letter of your rule they are "later". I list them as must fix because they answer question 1 and are what this delta set out to stop. In most of them base printed what Node prints. M4 meets your rule as written.

## Must fix

**M1. A write is lost silently when the fallback may itself be null or undefined.**
```ts
// settings: { confs?: Conf[]; loose?: Loose[] }; Loose.retries is number | null
for (const c of settings.confs?.filter((c) => c.retries > 0) ?? settings.loose ?? []) c.path += "!";
```
- **Outputs:** confs[0].path is `a!` on Node and base, `a` on new and old.
- **Extent:** 18 programs lose the write this way. They cover `||`, `forEach`, a const, a return, a property, an optional parameter, `slice`, `toSorted`, `Object.values`, a spread, and a `Loose[] | string` fallback. Base was right in all 18.
- **Cause:** `copiesElementsOf` (`pts/lower/short_circuits.go:386-388`) returns false unless `target` is a plain `*ir.Array`. Here it is the union `Loose[] | undefined`, so the check at line 369 is skipped. With `settings.loose!` or `(settings.loose ?? [])` the same program is refused, as intended.
- **Second way in:** `groups.filter(…) ?? some(more) ?? others`, where `more` has a wider element type, also loses the write (3 programs). `keepsOtherArray` (line 410) skips new arrays, so the check at 369 never seems to be reached (inferred from reading).

**M2. `makesElements` says "made" although a callback has kept the element.**
```ts
const unique = some(confs)?.map((c) => ({ path: c.path, retries: c.retries }))
  .filter((c) => { if (seen.has(c.path)) return false; seen.set(c.path, c); return true; }) ?? loose;
for (const c of unique) c.path += "!";   // then print seen's paths
```
- **Outputs:** `a!,b!` on Node and base, `a,b` on new and old.
- **Extent:** the same happens with a `sort` or `toSorted` comparator, with the callback's third parameter, and inside a nested array.
- **Cause:** `pts/lower/new_elements.go:38` looks only at the receiver, never at the callback.

**M3. Records are always taken as made.**
```ts
const src: Record<string, string[]> = { a: ["x"] };   // recs: Record<string, (string | number)[]>[]
(some([1])?.map(() => ({ ...src })) ?? recs).forEach((r) => { const t: (string | number)[] = r["a"]; t.push(7); });
```
- **Outputs:** src is `{"a":["x",7]}` on Node and base, `{"a":["x"]}` on new and old.
- **Extent:** `({ a: g.tags })` into a record loses the write too, but there base does as well.
- **Cause:** `propertyType` is nil for a map type, so `makesProperty` (lines 91-92) and `spreadsAsItIs` (106-107) accept everything.

**M4. Ordinary programs that make their elements are refused.**
```ts
for (const c of some(rows)?.map((r) => { const o = { id: r.id, name: r.name }; return o; }) ?? loose) console.log(c.id, c.name);
```
- **Outputs:** `1 a / 2 b` on Node, old and base; PTS1001 on new.
- **Extent:** in one batch of 55, new refused 30 programs that old ran correctly. Four of those are right by D-246, because something else holds the elements. The other 26 are not, and base also ran 17 of them correctly.
- **Base also ran these correctly:**
  - a callback's const
  - `({…}) as Item`
  - `flatMap`, `.concat([{…}])` and `.toSpliced`
  - `Array.from(rows.map(…))`
  - an object-rest result
  - a named mapper or a class instance (more debatable)
- **Base failed on these:**
  - nested `[...r.tags]`, `r.tags.slice()`, `split` and `Object.keys`
  - `{ ...r, tags: r.tags.map(…) }`
  - `[string, number]` pairs
- **Cause:** `makesValue` follows no const and no `as`. `makesElements` knows only `map`, `Array.from` with a mapper, and the same-elements methods. Neither accepts a nested new array whose elements go as they are.
- **Workaround:** annotating the callback `(r): Loose =>` works.

## Later
- **Test gap:** no test covers the `defer delete` fix. With that line removed, both new tests still pass. Line 42 of the error test types `box` as `SubBox`, which is refused for another reason. `SubBox | null` prints the wrong result without the fix and is refused with it.
- **Test gap:** no test covers `spreadsAsItIs`. Making it always true also passes both tests.
- `(a && subs) || (b && more) || bases` and `(x ?? more) || bases` are still refused, as on old; base ran them. `fallbackArray` looks only at the direct parent.
- `flag || shapes`, where the flag may be `true` or a number, is refused on new and old; base ran it.
- `loose ?? confs.filter(…)` and `cur ??= confs.filter(…)` lose writes on all three compilers (C451).
- With `pos?: {…}` in the fallback type, `if (c.pos) c.pos.x++` is lost on new and old; base threw.
- Generated C grows exponentially with recursive object types, on all three compilers.

## Your questions
1. **Wrongly "made":** yes, see M2 and M3. An outer object, a parameter, its property, a shorthand, a conditional, an assignment inside the literal and a nested `map` are all refused correctly.
2. **Refusals:** yes, see M4.
3. **`implies`:** correct on all 11 recursive and mutually recursive programs. In theory it is now exponential, but old takes about as long on the same types because expanding type names is already exponential.
4. **`fallbackArray`:** correct for `false`, `0`, `NaN`, `""`, null, undefined and a zero enum member. BigInt isn't supported.
5. **Tests:** both fail on old. Removing the `||` change or the elements check makes one of them fail; removing `defer delete` doesn't.

## The leftover C files

| Folder | Program | Compiler | Size |
|---|---|---|---|
| `pts-build-3690838578` | `ring_9_1_0` | new | 994 MB |
| `pts-build-2782087204` | `ast_7_2_0` | old | 210 MB, cut off |
| `pts-build-1294118430` | `ring_8_1_1` | base | 100 MB |

I matched compilers to folders by timestamp and run order. **This is not a finding against the new compiler:** new and old generate the same number of bytes at all 12 sizes where both compile. For interfaces that all refer to each other, 4 to 8 of them give 56 KB, 229 KB, 1.4 MB, 11 MB and 100 MB.

## What I ran
- **Programs:** 228 new ones on Node, new, old and base, plus 23 type-graph programs for timing.
- **Mutants:** seven mutated compilers against the programs of the two new tests, run directly rather than through the Go test harness.
- **Not checked:** the full suite, AllInstances, sanitizers, `.par`, other targets, and the earlier rounds' programs.
- **Cleanup:** the three folders, the mutant binaries and my worktree are deleted, and nothing is left running. An earlier cleanup command was denied by the permission check; I deleted only after your message named the paths. My builds also added to the shared Go build cache, which I left alone.

Programs are in `/tmp/h19n/rev11/c/*.cases` (M1 is in `m.cases` and `a.cases`, M2 in `m.cases`, M3 in `b.cases`, M4 in `s.cases`). The type-graph programs are in `/tmp/h19n/rev11/q3`.
