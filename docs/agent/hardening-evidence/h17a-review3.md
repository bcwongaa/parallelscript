# H17a review 3: ready

Delta review of `f7238a412` (review 2's fix, C409) against `e68e1f0ed`, slice base `be83630b5`, by a fresh `reviewer` subagent (claude-opus-5-5), 2026-12-10, in the worktree `/tmp/h17a-review3`, while the parent ran the four-job suite on a separate snapshot. Its report follows verbatim, apart from this header. Probe archive: `h17a-review3-probes.tar.gz` (333 entries, `MANIFEST.txt`; checked by the parent: no private keys, no binaries). The parent's disposition follows the report.

## Report

# H17a review 3 (delta review of `f7238a412c`): READY

The C409 fix is correct and well-typed. The new test locks C409, review 2's mutant m2, and all four mutants I added. Every in-scope probe I wrote prints exactly what Node prints. I found nothing in H17a's scope (C248, C250, C406, C409) that is still wrong.

I found three pre-existing bugs outside the slice. One of them (P1 below) is an everyday case of C410 that C410's current wording misses, and it is worth widening C410 or re-prioritising it.

Builds compared:
- **candidate:** `/tmp/h17a-review3` (`f7238a412c`)
- **previous:** `/tmp/h17a-review2` (`e68e1f0ed`)
- **base:** `/tmp/h17a-review-base` (`be83630b5`)
- **Node:** v24.21.0

Probe archive: `/tmp/h17a-review3-out/h17a-review3-probes.tar.gz` (333 entries, with `MANIFEST.txt`). It contains no binaries and no private keys. I deleted the mutant CLIs and cache directories, and the worktree and main repo are clean.

## Findings in scope

None.

## 1. Is the new conditional well-typed in every branch?

`pts/lower/instances.go:685-686`, `passedAsIs`. The rewrap only happens when `want[i] != params[i]` (line 652), so I went through each branch:
- **`want == params`:** the rewrap is switched off, so `maybePassed`'s own conditional (type `params[i]`, which equals `want[i]`) passes through unchanged.
- **`isErasedRest`, `leftOut`:** they can't be reached with a rewrap. A rest parameter is never optional, and `maybePassed`'s present branch is never a `LeftOut`.
- **`isBoxed && passesAsIs`:** this is the only branch that can produce the new conditional. Both branches now have the present value's type, so the conditional is well-typed.
- **`typedPrimitive`:** it can't be reached with a rewrap from `keyedInstanceCall`. `convertArguments` (`lower.go:2328`) never calls `maybePassed` for a dynamic argument when the erased parameter is a dynamic value, because `maybeUndefinedFor(Value, Value)` is false. If it were reached, the type would be `want[i]`, the same as before.

`passedAsIs` has exactly one caller, `keyedInstanceCall` (`instances.go:552`). It is reached through `namedInstanceCall` from `objects.go:1836` (shape), `objects.go:1859` (interface) and `union_objects.go:174` (union receiver), and from `element_calls.go:277` (keyed). `keyedInstanceCall` binds the conditional once into `argumentN`. It converts that to the instance's parameter for the typed call (`:579`) and to the dynamic value for the Otherwise call (`:578`). The dispatched, value and literal paths go through `instanceCall`/`typedArguments`, which uses the instance's types directly, so the delta doesn't touch them.

Generated C (`p/a1/shapes.cand.c`, `p/a8/present_type_edges.cand.c`):
- **Same type, no conversion:** `double argument2 = (arg == UNDEFINED) ? 0.0 : pts_value_as_number(arg)` is passed as it is.
- **Into a union:** the same, then `pts_value_from_number(argument2)`.
- **Objects:** the left-out value is `0`, and `pts_value_from_object(NULL)` is just the bits 0. The null type gives `PTS_VALUE_NULL`.
- **Instances:** every instance reads `a_given ? … : PTS_VALUE_UNDEFINED`, so the flag decides.

## 2. Single evaluation, and the flag decides

`arg` is a temporary that is evaluated once. Getters on a class, through an interface and on a literal run exactly once per call (`p/a6`), and the order lines match Node.

On the candidate, these probes print Node's lines:
- `p/a1`: the four by-name paths, with numbers, unions, `T = number | undefined`, strings, booleans, objects and arrays.
- `p/a2`: the left-out value of each present type converted into a union: function, Map, Date, RegExp, `Box|null`, tuple, `string[]`, class into an interface (plain, `| null`, keyed), enum, literal, `-0`, NaN, a union into a wider union, nested Box. Previous and base throw here.
- `p/a3`: `.par` at `PTS_THREADS=4` equals the sequential twin on Node; also an `await` as the argument, a `yield` in another argument, and closures.
- `p/a5`: defaults `a: T = x` and `a?: T | undefined` with union T.
- `p/a7`: integers into `T = number`.
- `p/a8`: edge present types (null type, interface-typed value, shape into an object union, `true`, a literal).
- `p/a9`: two maybe-undefined arguments plus a rest parameter.
- `p/a10`: `object`, `{}`, `unknown` present values.

The Otherwise path taken at run time (objects reached through `any`, `p/a4`): what each method receives (optional, required, default, rest, an untyped literal) equals Node, so the boxed left-out value is ignored when the flag is false.

## 3. Test quality and mutants

`run/optional_type_parameter_present_union.pts`:
- On previous it is RED: `Expected Box<number>, got Box<any>`.
- On base it is PTS1001.
- On the candidate it is GREEN under both `TestRun` and `TestRunMatchesNode`.

| Mutant on line 686 | Killed by |
|---|---|
| M1 `LeftOut{want[i]}` (a revert, i.e. C409) | the new test only |
| M2 no conditional (the flag alone decides) | the new test only (its object line) |
| M3 `LeftOut{maybe.Type()}` | the new test and the C406 test |
| M4 branches swapped | the new test |
| M5 review 2's m2 (present value dropped) | the new test only |

For M2 I also ran a focused `go test` with the overlay across 997 `optional_*|generic_*|default_params_*` cases: 898 pass, 97 skip, 2 fail, and both failures are the new test. The margin is thin (one line of one test catches M2), but it is sufficient.

## 4. Replay of review 2's probes

On the candidate, 29 of the 32 probes equal Node byte for byte, so the parent's count is confirmed. I also ran `g1_par` at 4 threads, and it equals the sequential Node output.

The three that differ:
- **`k15`:** the `ifc` lines are C411. Its `sub` lines are now correct, where base threw.
- **`oos/iface_from_call_result`:** C411.
- **`oos/yield_maybe_undefined`:** C410.

All three equal previous's output, and the two `oos` probes equal base's.

## Checked and fine

- **Suite slices:**
  - The focused `TestRun|TestRunMatchesNode` selection on `optional_*|generic_fallback_*|default_params_*`: 104 pass, 16 skip, 0 fail (60 files × 2).
  - `go test ./pts/lower/...`: ok.
  - `TestCompilerFailsCleanly` with `PTS_SMOKE_FILTER` on the five H17a tests: pass.
- **emit-c sweep:** previous against candidate on 149 tests with optional T-typed parameters gives 148 the same and 1 changed, the new test (previous emitted the fallback's C with 0 instance lookups; the candidate has 9). This is consistent with the parent's 1,968-program sweep.
- **Not bugs:** the D-192 `Box<any>` checks seen in `p/a4`, and `as number` of null throwing (`p/oos/as_number_of_null.pts`, which SPEC documents as a checked downcast).

## Pre-existing bugs, outside the delta (base behaves identically)

- **P1 (Medium–High): C410's cause, with everyday triggers.** `m.get(k)`, `xs.pop()`, `xs.find(…)` and `xs.at(i)` given for `a?: T` in a by-name call throw `Expected number, got undefined` where Node passes undefined. A direct class call and a generic function work.
  - The C is `argument2 = pts_value_to_number_checked(pts_map_get_value(…)); argument3 = true;`. The argument goes through the `typedPrimitive` check at `instances.go:671-676`, and the flag is a constant true from `lower.go:2342`.
  - Repro: `p/b2/map_get_into_optional_T.pts`, `p/b2/dynamic_maybe_sources.pts`.
  - Recommendation: widen C410's description beyond `yield`.
- **P2 (Medium): a default where T holds undefined.** `a: T = x` behind an interface's `a?: T`, with T holding undefined (`number | undefined`, `string | undefined`, `undefined`), on a class or an object literal. The instance-table entry is `{"d", &pts_check_1, NULL}`, so the erased copy's `Box<any>` fails the check. This happens even with a literal argument or none, and a direct class call works. It is close to the H17 reproducer's cause 4 (`fitsInstance`). Repro: `p/b1/default_T_with_undefined_variants.pts`. Suggestion: record it for H17b.
- **P3 (Low–Medium): integers into a union T.** `i32`/`u8` given where a by-name instance takes a union T throws a `Box<any>` TypeError, because `passesAsIs` only accepts an integer into `number` (`instances.go:823`). Repro: `p/b3/integer_into_union_T.pts`. Suggestion: H29.
- **Known, by design (D-191/D-192):** an `any` argument keeps the erased copy, and its `Box<any>` fails the check. Repro: `p/b3/any_into_optional_T.pts`.

## Parent disposition

- **Verdict accepted.** The parent's own evidence agrees: RED of the new test on `e68e1f0ed`, the focused selection, the m2 mutant, the replay (29 / 32) and the 1,968-program emit-c sweep (`h17a.md`, review 2 section), and the four-job suite on `f7238a412` below.
- **P1 → C410, widened** to every dynamic source tsc types `T | undefined` (`Map.get`, `pop`, `find`, `at`, a `yield`): open, H29. It is pre-existing and outside H17a's flag-type scope; base gives the same TypeError.
- **P2 → C412 → H17b.** Parent check: the H17b work in progress (`h17b-wip`, rebased on `f7238a412`) does not fix it either (`b1/*` still throw the `Box<any>` TypeError there); H17b takes it, being H17's own family (a defaulted generic method's instance behind an interface).
- **P3 → C413 → H29.**
