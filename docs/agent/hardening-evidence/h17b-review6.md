# H17b reviews 5 and 6: the delta review of C433, READY

2026-12-12 and 2026-12-13, claude-opus-5-5.

**Review 5 (2026-12-12) didn't report.** A fresh `reviewer` started the delta review of `695f0ac70a` (the C432 and C433 fix) at 16:38. At 16:55 it stopped on an infrastructure error, as did the H18 `reproducer` beside it and then their session: `API Error: 400 unknown provider for model claude-opus-5-5`. This was not a content refusal. Its probes are in [h17b-review5-probes.tar.gz](h17b-review5-probes.tar.gz), without binaries, caches or its copies of earlier reviews' directories. They include `p/h/h01*`, the iterator-result probes review 6 classified as F1, and the mutants `h2_one_member` and `m0_identity`.

**Review 6 (2026-12-13)** was a fresh `reviewer` briefed with reviews 3 and 4, review 5's probes and the three builds: candidate `695f0ac70a` (`/tmp/h17b-snap5`), `82d5215fd` (`/tmp/h17b-snap3`) and base `5fd646393` (`/tmp/h17b-review-base`). It ran beside the parent's four-job suite, one probe at a time until the suite finished, and returned **READY**. Probes, outputs, mutant diffs, the emit-c sweep and the replay are in [h17b-review6-probes.tar.gz](h17b-review6-probes.tar.gz), indexed in `MANIFEST.txt`. Its report follows as it returned it.

## Verdict: READY

The union branch is sound. Every probe it handles prints Node's output. Nothing that matched Node on 82d5215fd now differs, sanitizer and thread runs are clean, and no form gives a wrong value or PTS9001. All three findings are P3 and fail the same way without a default on the base, so under D-241 they go to H29 and don't block.

## Why the union branch is sound (code)
- **Membership test** (`pts/lower/adapted_methods.go:196-203`): `u.Has` compares by identity (`pts/ir/ir.go:340`). The IR makes one type per union, array, function signature, map and generic-class instance, so identity means the same IR type and the same representation. Two TypeScript types that map to different IR types fail the test, which only keeps the old erased copy.
- **The conversion can't fail and changes nothing at run time** (`adapted_methods.go:257-261`). When every member is in the call's union, `toUnion` takes its first branch (`pts/lower/unions.go:278`) and returns `ToUnion`, which cgen emits as `e.box(x)` (`pts/cgen/cgen.go:923`). For a value that is already a union, that is the value itself.
- A mutant that skips this conversion emits identical C for the committed test and four probes. So nothing in the union branch can trigger the take-back; take-back only happens for argument failures, as before.

## Findings (all P3, pre-existing → H29, none in scope)

**F1. Iterator-result unions; review 5's h01 classified.**
- **h01** fails before `unionMember` matters. Called directly, its instance doesn't lower on any build: `p/h/h01d_iterresult_direct.pts` gives `PTS1001: converting {done: boolean; value: Box | undefined} to Done | {done: boolean; value: Box}`. Through the interface the trial is dropped and the erased copy throws.
- `h01_iterresult_default` (default): candidate and 82d `threw Expected Box | undefined, got Box<any>` twice; base PTS1001; Node `yield 2 s / done undefined / yield 2 t`.
- `h01b_iterresult_nodefault`: the same TypeError on all three builds.
- **h02** is the same pattern with an instance that does lower, and the strict all-members check is what rejects it. `p/h/h02_iterresult_lowering.pts` (default): candidate and 82d throw the TypeError; base PTS1001; Node prints the yields. `h02b` (no default): the TypeError on all three.
- Letting `l.convert` decide works here: it converts this union through `asResult`, D-109's read-by-name path. Mutant mD (`return result` for any union result) and review 5's h2 (one member suffices) both print Node's output on h02 and h02b. mD is identical to the candidate on the other 33 probes, with no PTS9001; C434's subclass forms are still taken back.
- This contradicts `h17b-review4.md`'s statement that h2 is "output-equivalent" and that "tsc rejects a result union with a member outside the call's union". tsc accepts structurally compatible classes such as `Done`.
- Suggestion: add this to C434, and consider replacing the `Has` loop with "any union, let `l.convert` decide".

**F2. A class instance where the call's union has an interface, a shape or a function member: silent divergence.**
- `p/u/u11_c434_family.pts`: the result `Box<T> | null` behind `HasValue<T> | null | undefined`, or behind an inline shape, gives `iface 2 fi false`, where Node prints `true`. Same on candidate and 82d; base PTS1001.
- `u11b` (no default): the same on base.
- `u11c` (no default, all three builds): `same object false false`, then `Uncaught TypeError: Expected Box<number>, got Box<any>`. The erased copy's object is copied into the interface, so identity is lost.
- `p/u/u15b_fn_fewer_nodefault.pts`: a function member with fewer parameters (`((y: T) => Box<T>) | null` behind `((y: T, z?: string) => Box<T>) | null | undefined`) throws `Expected Box<number>, got Box<any>` on all three; Node prints `fn 3 t`.

**F3. Array results lose identity (unrelated to H17b).**
- When a generic method's erased copy makes no generic-class instance, an interface call returns a copy of its array result: `p/i/i03_iface_array_identity.pts` and `i04`, exact signature, no default, all three builds, versus Node's `true`. This is also matrix kind `k12`.

## Test quality
- **mA** (no union results) is killed by the committed test and by 17 of my probes.
- **mC** (skip the union conversion) emits identical C, so it is equivalent and needs no test.
- **mD** and review 5's **h2** survive the committed test. They are not equivalent (see h02), but they are strictly better, so this hides no defect.
- The committed test's narrower-union lines only ever return boxes. `p/u/u01_nullish.pts` covers null and undefined staying distinct, and mC shows there is no generated code to pin there.

## Checked and fine
1. **The union branch.** Every one of these probes prints Node's output on the candidate (82d threw `Box<any>` unless noted), and the `_adapted` functions are present in the C (checked by grep):
   - `p/u/u01_nullish.pts`: null and undefined kept apart; `?.` and `??`.
   - `p/u/u02_two_instances.pts`: `Box<T> | Box<string>` at T = number, string and `Box<number>`.
   - `p/u/u03_literals.pts`: string, number and boolean literal members and enum members.
   - `p/u/u04_shapes_ifaces.pts`, `u14_shapes_inline.pts`, `u15_iface_instances_overrides.pts`: interfaces, two instances of a generic interface, alias versus inline object types, optional properties, readonly arrays.
   - `p/u/u05_funcs_arrays.pts`: function, array, tuple and Map members; array identity and `push` now match Node.
   - `p/u/u06_nested.pts`: nested unions, and T itself `number | string`, `number | undefined` or `null`.
   - `p/u/u07_ints.pts`: int, u8 and i32 as T. It differs from Node only in int precision, which is by spec.
   - `p/u/u09_values.pts`: generic arrows capturing state made in a loop (D-190), literal methods, method values, `bind`, a generic class's generic method, a default reading `this`.
   - `p/u/u10_fewer_twoboxes.pts`: the Fewer and two-boxes forms crossed with narrower unions.
   - `u15c_override_nodefault.pts`: a generic override with a narrower result, which also fixes the base's no-default form.
   - `u17_recursion.pts`: recursion through the interface at depth 45.
   - Honest PTS1001 everywhere, the same without a default on the base: `u01b`/`u01c` and `u02b`/`u02c`, where the erased signatures differ.
   - The committed test prints its 19 expected lines, which equal Node's.
2. **No regression.**
   - emit-c sweep, 82d's CLI against the candidate, over 1,952 `.pts` files (`pts/tests/{run,corpus,errors,stress}` and `docs`): 1,951 identical; the only changed file is the new test.
   - Reviews 3 and 4's 183 probes rebuilt on snap5: all identical to review 5's snap4 run. 18 changed against 82d and all now match Node; the 50 that don't match Node are unchanged since 82d.
   - Review 5's 25-kind matrix: byte-identical to its earlier run. 21 kinds match Node; k09, k10, k20 and k24 are PTS1001 on all three builds.
3. **Threads and GC.**
   - `p/par/q01_par_union.pts` (`true 25702578`) and `q02_par_closures.pts` (`true 33641205`) match their Node twins at `PTS_THREADS` 1, 2 and 4.
   - Both are clean at 4 threads under sanitize, tsan (`GC_DONT_GC=1`) and publication. q01 is also clean under sanitize at 1 thread.
   - Under ASan+UBSan at 1 thread, u01, u02, u03, u05, u06 and u09 are clean and give the same output as the normal build. The committed test is clean at 1 and 4 threads.
   - The AllInstances-only lowering emits the same C as the full lowering for every probe that compiles (`tools/allinst-cand.txt`), so nothing passes through a silent fallback.
4. **Not findings:**
   - `u12` `any num`: D-070's checked boundary, same message on 82d.
   - A detached literal method that reads `this`: kept bound, per D-044's rejected alternative.

I ran nothing in `/tmp/h17b-snap5`. I did see its four-job suite finish: `suite.exit` 0, empty stderr, CLI sha256 and file hashes unchanged before and after.

## The parent's replay and disposition

**Replay.** The parent rebuilt seven of the reviewer's finding probes on the three CLIs and ran them under Node 24.21.0 (`run4.sh` and outputs in [h17b-review6-parent.tar.gz](h17b-review6-parent.tar.gz)). Each matched the report:

| probe | candidate | `82d5215fd` | base `5fd646393` | Node |
|---|---|---|---|---|
| `h02_iterresult_lowering` (default) | `threw Expected Box \| undefined, got Box<any>` ×2 | the same | PTS1001 | `yield 2 s` … |
| `h02b_…_nodefault` | the same TypeError | the same | the same | the same as above |
| `u11_c434_family` (default) | `sub threw … SubBox<any>`, `iface 2 fi false`, `shape 3 fs false` | the same | PTS1001 | `… true` ×3 |
| `u11b_…_nodefault` | `sub threw …`, `iface 2 t false`, `shape 3 t false` | the same | the same | `… true` ×3 |
| `u15b_fn_fewer_nodefault` | `fn threw Expected Box<number>, got Box<any>` | the same | the same | `fn 3 t` |
| `i03_iface_array_identity` | `exact false` … `direct true` … | the same | the same | `true` ×6 |

`u11c` was also replayed: it differs from Node on all three builds.

**Disposition.** Each finding's form without a default fails the same way on the base, and each defaulted form was PTS1001 there. They meet D-241's bar: a defaulted form works wherever the same form without the default works. They are recorded as follows; the slice is not reopened.
- **C435** (F1): a generic instance whose result is a union of the call's union's members up to structure (an iterator-result union with a class `Done`) keeps the erased copy and throws. Review 6's mutant mD, which lets `l.convert` decide for any union result, prints Node's output there and is identical elsewhere. It is H29's candidate fix, with C434.
- **C436** (F2): a class instance returned where the call's union has an interface or a shape member is copied, so `===` with the original is false (a silent divergence); a function member with fewer parameters throws. Pre-existing; → H29 (D-094's rule that a copy must not be observable).
- **C437** (F3): an interface call of a generic method whose erased copy makes no generic-class instance returns a copy of its array result (`===` false). Pre-existing; → H29.

**Correction to review 4.** Its "Mutants" paragraph said mutant h2 is output-equivalent because tsc rejects a result union with a member outside the call's union. tsc accepts a structurally compatible class there (`Done` for `IteratorReturnResult<undefined>`), and h2 changes h02's and h02b's output to Node's (F1). h2 and mD are improvements the committed test doesn't pin, not equivalent mutants. No defect is hidden: both are better than the committed code on those forms and identical elsewhere.
