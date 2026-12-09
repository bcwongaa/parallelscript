# H17a review 1: not ready

Review of `2c6eea741` (the H16 follow-up, C402) and `13c9f3a08` (H17a, D-240) as a delta from `be83630b5`, by a fresh `reviewer` subagent (claude-opus-5-5), 2026-12-09, in the worktrees `/tmp/h17a-review` (candidate) and `/tmp/h17a-review-base` (base). Its report follows verbatim, apart from this header. Probe archive: `h17a-review1-probes.tar.gz` (242 entries, `MANIFEST.txt`; checked by the parent: no private keys, no binaries). The parent's disposition follows the report.

## Report

**NOT READY.** D-240 fixes C248 for `a?: number`. When the optional parameter is typed with the method's own type parameter (`a?: T`), calls by name now compile and then throw a wrong TypeError at run time. For the keyed call, base gave a PTS1001 at compile time instead.

Every probe below ran on the candidate (`/tmp/h17a-review`, 13c9f3a08), on base (`/tmp/h17a-review-base`, be83630b5) and on Node 24. I ran one heavy job at a time, because `SUITE_DONE` never appeared while I worked.

### Findings

#### F1 (High): a maybe-undefined argument for `a?: T` throws `Expected number, got undefined`
- **Where:** `pts/lower/instances.go:666`, the `typedPrimitive` branch of `passedAsIs`, reached through `pts/lower/unions.go:1026`.
- **Cause (verified):** `maybePassed` returns `Conditional{x === undefined, LeftOut{Value}, Box(x)}`. For `a?: T` the erased parameter is `Value` and the instance's is `number`. So `passedAsIs` applies D-070's check to the whole conditional, including its left-out branch. The emitted C in `/tmp/h17a-review-out/p/d3/cand.c` shows it: `double argument2 = pts_value_to_number_checked(((arg == PTS_VALUE_UNDEFINED) ? PTS_VALUE_UNDEFINED : …));`. Before D-240 this path was never reached, because the flag's conversion failed first.
- **Repros and results:**
  - `p/d11/keyed_optional_T.pts` (keyed call, D-194): Node prints `keyed 9`. Candidate: `Uncaught TypeError: Expected number, got undefined`. Base: compile-time `PTS1001: converting boolean to given`, an honest refusal.
  - `p/d4/generic_optional_T_shapes.pts`: Node prints `value 6 / dispatched 7 / literal 8 / keyed 9 / union s`. The candidate gets value and dispatched right, but literal, keyed and union throw `Expected number, got undefined` and `Expected number | string, got undefined`. Base refuses the whole program (PTS1001 at lines 20, 34, 47).
  - `p/d1/generic_optional_T.pts` and `p/d3/generic_optional_T_statement.pts` (interface call by name): Node prints `a u`, `b1 6`. The candidate throws before the method runs. Base falls back, runs the method, then fails with `Expected Box<number>, got Box<any>`. Both are wrong, in different ways.
  - `p/d10` (object `T`): the call keeps its erased copy and fails with `Expected Box<P>, got Box<any>`. Base does the same.
- **Fix confirmed in a probe build, not committed:** `mut/fixprobe_passedAsIs.diff` is a 10-line overlay. When the argument is maybePassed's conditional, it passes `Conditional{Cond, LeftOut{want[i]}, inner value}`. With it, d1, d3, d4, d10 and d11 all print what Node prints, and the three H17a tests still match their expect blocks.
- **Docs:** this contradicts D-240's "fixes every caller of maybePassed at once". `optional_before_rest_interface_calls.pts` has no `a?: T` case, so the suite can't see this.

#### F2 (Medium): C404's "no end-to-end trigger" is wrong
- **Where:** the header notes in the six `generic_fallback_spares_unrelated_*.pts` tests and `pts/driver/narrow_fallback_test.go:242`.
- **Repros:**
  - `p/c404/c3.pts`: a call by name, `m.f<number, Ov>(1, loose)`, where `Ov` is an overloaded function type, the parameter is one the result doesn't hold, and the argument is `any`. AllInstances fails at that site only (`PTS1001: overloaded function types (Ov) are not supported yet`). A whole-program ValueInstances build has 0 lookups by name. The driver's fallbacks keep 1, so the victim prints `victim 6`. Candidate, base and Node all print `victim 6` / `trigger ran 2` (`c3.h17probe2.txt`).
  - `p/c404/c5.pts`: the same trigger at a value call and a dispatched call, both with rest parameters. It fails at AllInstances and at ValueInstances alone; with fallbacks it passes and the victim keeps its instance.
  - A keyed variant (`c4`) fails at every level, so it is not a trigger.
- **What to change:** c3 and c5 can replace C248 as the trigger in the six tests. The narrowing has had no end-to-end test since D-240. Base behaves the same, so these triggers are not new.

#### F3 (Low): C402 is not closed for functions nested in a value
- **Where:** `pts/runtime/src/map.c:405` checks only a function at the top level. Underneath, `string.c:410` still calls `pts_panic`, and the tuple join at `array.c:750` reaches it.
- **Repro:** `p/h3/nested_function.pts`. A tuple header value holding a function still ends the process with an uncaught `TypeError: converting a function to a string…`; Node prints `in-tuple 1,(n) => n`. An array holding a function silently becomes `[object Object]`. Base does both too.
- **Paths that are now catchable** (`p/h2/function_paths.pts`): getters returning a function, class fields, object-literal methods, `any` inits, an undeclared ResponseInit `headers`, and `Response.json`. The C402 row's "a TypeError that `catch` stops" holds only for top-level values.
- **Docs:** C402's intentional difference is recorded in CONSOLIDATED and the test header, but not in DECISIONS or `REVIEW_LATER.md`.

#### F4 (Low, pre-existing): `fetch` init errors throw synchronously
- **Repro:** `p/h5/fetch_function_header.pts`. `fetch(url, init)` throws at the call, where Node returns a promise that rejects. So `.catch()` on the promise misses the error; `try`/`await` still catches it.
- Base does the same for D-239's wrong-member-type TypeError (`fetch_wrong_member_only.pts`). This isn't recorded anywhere.

#### F5 (Low, already known as C207/C323): argument evaluated before the receiver
- **Repro:** `p/d5/receiver_order.pts`. `getM().f(maybe(), 1, 2)` runs `arg, receiver`; Node runs `receiver, arg`.
- It is old for non-generic calls (`p/d6`, base the same). D-240 now also routes generic calls by name through this path. No test checks this order.

### Checked and fine (verified)
- **Header walk performance change:** behaviour is identical. The candidate prints exactly what base prints for unset fields, Errors (inherited, own and subclassed), frozen objects, subclass layouts, accessors and empty strings (`p/h1`). No NULL string slot was reachable from a program (`p/h4`), so the NULL check is defensive only. `request_init_shape.pts` covers the Error hoist.
- **The flag as a `given` elsewhere:** it works across `await` and `yield` (`p/d7`), in `.par` callbacks with 4 threads (`p/d9`), and in `?.` calls, optional value calls, `super`, generic class methods, static methods and function declarations (`p/d5`, `p/d12`). Each argument is evaluated once. No consumer expected a boolean, and `boxAs` never sees the flag.
- **Expect blocks:** all new tests match Node 24, except `fetch_init_undeclared_member_types`, which differs only on its documented intentional lines (`p/expect`).
- **H17b's skipped tests:** with the skip line removed, all four fail on the candidate (three PTS1001, one `Box<any>` TypeError), as their skip lines say.
- **Mutants:**
  - A flag that is always true is caught by two of the H17a tests (`mut/m1.*`).
  - Without the function check, `fetch_init_undeclared_member_types` fails. The parent's RED log shows this.
- **Docs:** the emit-c sweep counts in `results.txt` (1,839 same, 124 changed) and the six fallback tests lowering at AllInstances (all except `several`) match what the parent recorded.

### Out of scope (pre-existing)
- A `yield` inside a generic call's rest arguments still keeps the erased copy (`p/d8`; base the same). This is left over from C205.
- An unassigned string field reads `""` where Node reads `"undefined"` (`p/h4`).

The probes are packed in `/tmp/h17a-review-out/h17a-review-probes.tar.gz` (MANIFEST.txt inside: sources, outputs and diffs; no binaries or keys). I removed the binaries and caches I built, left `/tmp/h17a-review` and the main repo untouched, and touched `/tmp/h17a-review-out/DONE`.

## Parent disposition (2026-12-09)

- **F1 → C406, fixed.** Reproduced: the parent's new `run/optional_type_parameter_maybe_undefined.pts` (the reviewer's `d4`, with its keyed call `d11`) fails on `13c9f3a08` (`literal`, `keyed` and `union` throw) and passes with the fix; the reviewer's `d1`, `d3` and `d10` print what Node prints with it. `passedAsIs` (`pts/lower/instances.go`) now unwraps `maybePassed`'s conditional, which only `maybePassed` builds (`Then: &ir.LeftOut`): the present value is passed by the usual rules and the conditional is rebuilt with the instance's `LeftOut`. D-240's "every caller at once" is corrected.
- **F2 → C404 fixed with new tests.** The reviewer's `c3` (a call by name), a constant-key form of it (`m["f"]`, parent) and `c5` (a value call and a dispatched call with rest parameters) fail at their AllInstances sites only and fall back narrowly; Node prints the same lines. They are `run/generic_fallback_spares_unrelated_overloaded_{call_site,constant_key_site,demand_sites}.pts`, listed in `needsNarrowing`. The five C248 tests stay as they are (they now show those programs keep every instance) with notes pointing at the new ones. A keyed call with a union key (`c4`) fails at every level, so that kind keeps no end-to-end trigger (recorded on C404).
- **F3 → C402 narrowed, the nested case is C407 (H29).** The top-level function in a header record is a catchable TypeError; a function nested in a tuple still reaches `pts_value_to_string`'s exit, and one nested in an array becomes `[object Object]`, as on base. C402's row now says top level only. The intentional difference is added to D-240 and `REVIEW_LATER.md`.
- **F4 → C408 (H29).** `fetch(url, init)` throws an init's TypeError synchronously where Node rejects the promise; pre-existing (D-239's wrong-member TypeError does the same on base).
- **F5 → C207/C323, unchanged.** Pre-existing evaluation order; noted on C323's row that generic calls by name now take that path too.
