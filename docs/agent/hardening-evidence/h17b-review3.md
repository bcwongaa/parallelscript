# H17b review 3: READY, with N1 (C432)

2026-12-12, claude-opus-5-5. A fresh `reviewer` reviewed the fix of review 2's findings (C422, C423) on the snapshot `/tmp/h17b-snap3`, whose code and tests are byte-identical to `82d5215fd`, against `8ef1ea442` (`/tmp/h17b-snap2`) and the base `5fd646393`. It returned **READY** with one lead, N1, which the parent fixed rather than deferring it: C432, below. The reviewer's probes: [h17b-review3-probes.tar.gz](h17b-review3-probes.tar.gz) (`MANIFEST.txt`; binaries and caches left out). Its report, as it returned it (reviewers can't write into the repo):

## Verdict: READY

The fix is correct on every probe the reviewer ran. Nothing that printed Node's output on `8ef1ea442` changed. Every H17b test is clean under ASan+UBSan at 1, 2 and 4 threads. One new lead (N1, P3, pre-existing cause), worth recording, not blocking.

## Findings

**N1: a generic method whose result is narrower than the interface's union result (P3; the cause is pre-existing, H17b exposes it in defaulted forms).** The interface's generic method returns `Box<T> | undefined`; the class's or literal's returns `Box<T>`. `fitsInstance` and `fittedInstance` accept only the same result or a subclass (`isCovariantResult`), so the instance-table entry stays empty, the call takes the erased copy, and the result check throws. Reproducers in `findings/N1_generic_union_result/`:

| reproducer | `82d5215fd` | `8ef1ea442` | base `5fd646393` | Node |
|---|---|---|---|---|
| `n1b_no_default.pts` (no default) | `Uncaught TypeError: Expected Box \| undefined, got Box<any>` | the same | the same | `2 px` |
| `n1a_default.pts` (a default, a `string \| undefined` argument) | the same TypeError | the same | PTS1001 | `2 c` |
| `n1c_left_out.pts` (a default the interface doesn't declare) | the same TypeError | the same | PTS1001 | `2 c` |

The non-generic form (`p/v/v10c_union_result_nongeneric.pts`) is an honest PTS1001 on all three builds. No regression against `8ef1ea442`, and the root cause breaks programs without defaults on the base too; but by C422's standard (PTS1001 on the base, a runtime error now) the defaulted forms are exposed by H17b. Suggested fix: let `fittedInstance` make an `instanceAdapter` where the instance's result converts into the call's union result.

**Test-quality notes (not defects).** The covariant-result `upcast` in `instanceAdapter` isn't pinned: mutant `x1_no_upcast` passes all 15 `default_param*` tests and `v03_covariant`; the C only loses a `(pts_class_Box *)` cast, which clang 18 accepts with a warning (`mut/v03.cand.c` against `mut/v03.x1.c`). The void branch of `instanceAdapter` looks unreachable: mutant `x2_void_as_return` changes no C on `v08_shapes`, which has a generic `log<T>(…): void` behind an interface; a void result never gets an instance demand.

## Checked and fine

1. **The fix** (`p/v`, `p/w`; each threw `Box<any>` on `8ef1ea442`, each prints Node's output on the candidate): closures capturing per-instance state, made in loops and factories, and a nested closure (`v01`, `v11`); `this` for a class, a literal and an abstract base (`v02`); covariant results through `string | undefined`, `any` and undeclared rest parameters (`v03`); failing trials, polymorphic recursion through the interface past the instance limit at depths 30 and 45 (`v04`–`v04c`); GC pressure on captured closures (`v06`); two defaults, `U | undefined`, a generic class, async, a generator, `T | undefined` (`v08`); one instance used as it is and through an adapter, a generic arrow in nested closures, a value inside a generic instance, a generic rest parameter (`v09c`); statics and arrays of values (`v12b`); C423's method values through an abstract base and a reslot, `bind` of methods and of capturing arrows, `bind` twice, values moved into shapes and `string | undefined` interfaces (`w01`, `w02`); controls without defaults, the same as Node on all three builds (`w03`). Dynamic arguments (`v07`): a number or `null` through `any` into a `string` default throws `TypeError: Expected string, got number`, as the direct call does on both builds: D-070's checked boundary. `.par` (`v05`, `v13`) at `PTS_THREADS` 1, 2 and 4 equals the sequential Node twins; `default_params_interfaces_par`, `v05` and `v13` are clean at 4 threads under the `tsan` profile (`GC_DONT_GC=1`) and the `publication` profile. Under AllInstances only, the 15 tests, `p/v` and `p/w` emit the same C as the full lowering, so nothing passes by a silent fallback (three probes fail AllInstances with the normal build's own PTS1001: C419's form in `v09`, `v09b`; `v10c`'s honest diagnostic).
2. **No regressions.** Review 2's 83 probes: 25 changed, all now Node's output; 58 byte-identical to `8ef1ea442`. Review 1's 52: 10 changed and match Node, 11 differ only in runner format, 31 unchanged. emit-c of 115 test files, `8ef1ea442` against the candidate: only the two new tests changed. `errors/default_parameters_not_yet.pts` gives the same two PTS1001; `default_params_callbacks` passes, also under sanitize.
3. **Triage of C424–C431.** All 23 probes that differ from Node, rebuilt on the base (`replay2/triage-base.txt`): 18 match the candidate byte for byte; `q24`, `q24b` (C425) fail their arrow lines on the base too (H17b fixed the method lines); `r06` (C431) is PTS1001 on the base too; `q07`, `q07b` intentional (C212). All the triage claims hold.
4. **Sanitize.** All 15 `pts/tests/run/default_param*.pts` tests under `PTS_BUILD_PROFILE=sanitize` at `PTS_THREADS` 1, 2 and 4: 45 of 45 match their `// expect:` blocks with empty stderr (`s/verdicts*.txt`); `nm` shows the ASan/UBSan hooks. Sanitize runs of `v01`, `v05`, `v06`, `v08`, `v11`, `w01`, `w02` at 1 and 4 threads are clean too.
5. **Mutants**, by emit-c on 741 files (the relevant part of `pts/tests/run` and every probe of reviews 1–3): m01 (`literalMethodForward`'s inner demand) changes no C: the outer demand by name already reaches the wrapped closure; m05 (walks drop `InstanceCall.This`) changes no C and is equivalent by construction (the only producer passes the same `this` local inside `Otherwise`); m10 and m12 change the C of 27 and 83 files, and all 110, built and run with the mutant, print what the candidate prints, so the variant path and D-078's fallback agree; f2 changes no C, and the new unit test fails with it (`used=false`).

Not checked by the reviewer: the full suite (the parent's run) and `go test ./pts/lower/...` as a whole.

## The parent's response: C432

N1 is in scope: its defaulted forms were PTS1001 before H17b and are runtime TypeErrors since, the standard C422 was held to. It is fixed as C432 rather than deferred.

**Cause.** An instance-table entry took an instance, or an adapter of it, only where the instance's result is the call's or a subclass of it (`isCovariantResult`). Where the call's generic signature returns a union (`Box<T> | undefined`) and the instance returns a member of it (`Box<T>`), the entry stayed empty and the call took the erased copy.

**Fix** (`adapted_methods.go`). `fittedInstance` also makes an `instanceAdapter` where the instance takes the call's parameters as they are (`callsAsIs`) or adapts them (`adaptsParams`) and its result is a member of the call's union result, or a subclass of one (`unionMember`). The adapter upcasts the result to that member and converts it into the union (`l.convert`; a conversion that fails takes the adapter back, so the entry stays empty as before). Only union widening is new: no conversion that could copy.

**RED and GREEN.** New test `run/default_params_generic_union_results.pts` (a class with a default and a `string | undefined` argument, also with a second type argument; a literal; an abstract base; a generic arrow value; a default the interface doesn't declare; no default; unions with `null` and with `string`; a subclass result through a union and as the call's result). On `82d5215fd` (`/tmp/h17b-snap3`): `class undefined threw Expected Box | undefined, got Box<any>` and the next two lines the same, then `Uncaught TypeError` at its top-level typed call, exit 1. The base gives PTS1001 for its defaulted classes. On the fix: Node's 14 lines. The reviewer's three reproducers print Node's output (`2 c`, `2 px`, `2 c`). Focused on the snapshot `/tmp/h17b-snap4` (`4a4648851` with the change's first version): review 2's selection plus `.*union.*`, **1,207 pass / 141 skip / 0 fail**.


**Mutants** (`h17b-r3/mkmut4.py`, `mut4.sh` in [h17b-review4-parent.tar.gz](h17b-review4-parent.tar.gz), against `/tmp/h17b-snap4`, the `default_param*` subtests of `TestRun` and `TestErrors`): g1 (no `unionMember` alternative), g3 (no upcast to a member that is a superclass of the instance's result) and g4 (`unionMember` takes exact members only) fail `default_params_generic_union_results`. g2, which dropped a `callsAsIs ||` alternative the first version of the fix had beside `adaptsParams`, passed every test, also after the test gained an instance with fewer parameters than the call (`Fewer`): `adaptsParamsAs` returns true once the instance's parameters run out, so it accepts every signature `callsAsIs` does. The alternative was redundant and is removed. Focused on the snapshot after that: **1,207 pass / 141 skip / 0 fail**; `go test -count=1 ./pts/lower/... ./pts/cgen/... ./pts/driver/...` ok.


Review 4 (the same reviewer, resumed) found the narrower-union form, N2: fixed as C433, with C434 recorded ([h17b-review4.md](h17b-review4.md)).

**The test-quality notes.** The new test runs the upcast path (a subclass result, also through a union), though, as the reviewer says, output alone can't catch a missing C cast that clang accepts. The void branch of `instanceAdapter` stays, as `adaptSkipping` has it: a void result gets no instance demand today.
