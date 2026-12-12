# H17b review 2: recovered probes, C422 and C423 fixed

2026-12-11 and 2026-12-12, claude-opus-5-5. Review 2 of `8ef1ea442` (C416's fix) started on 2026-12-11: a fresh `reviewer` in the read-only worktree `/tmp/h17b-review2`, beside the four-job suite on `/tmp/h17b-snap2`. Its session ended before it returned a verdict. The last thing it wrote was "Running the H17b tests under sanitize at 1, 2 and 4 threads." So there is **no review 2 report** and nothing here is a reviewer's READY. What survived is its probe directory, `/tmp/h17b-review2-out` (`MANIFEST.txt`): 81 programs with their outputs on the candidate, `0da62a380`, the base `5fd646393` and Node 24; ten reproducers in `findings/`; 20 mutants with their test logs; a replay of review 1's probes. Archive: [h17b-review2-probes.tar.gz](h17b-review2-probes.tar.gz), binaries and build caches left out.

The next session (2026-12-11, afternoon) fixed the ten reproducers in the working tree and replayed every probe of reviews 1 and 2 on the fix. It also started a `reproducer` on the leads in its own worktree. Both ended with `API Error: 400 unknown provider for model claude-opus-5-5` before any test was written or anything committed. This session recovered the uncommitted fix from the working tree and the replay from that session's transcript, wrote the tests and ran the rest. Parent artifacts: [h17b-review2-parent.tar.gz](h17b-review2-parent.tar.gz) (`h17b-r2fix/`: the replay; `h17b-r3/`: RED and GREEN outputs, mutants, the emit-c sweep).

## Leads the probes raise

| probes | on `8ef1ea442` | base `5fd646393` | decision |
|---|---|---|---|
| `findings/q12b_class_only`, `q18c_optional_vs_union_generic`, `q18f_any_param_generic`, `q18_rest_not_declared`; `p/q/q12`, `q12e`, `q18e` | `Uncaught TypeError: Expected Box<number>, got Box<any>` | PTS1001 for the class forms | **C422, a regression of H17b, fixed below.** A generic method or value with a default, an optional or a rest parameter, where the call's generic signature passes the argument as `string \| undefined` or `any`, or doesn't declare the rest parameter. `providesMethod` accepts the conversion, so the program compiles, but the instance table's entry stays empty |
| `findings/q12c_literal_only`, `q12d_value_only`, `q12g_abstract_generic_only` | the same TypeError | the same | **C422**, the same cause, for an object literal's method, a generic arrow or function given for a generic function type, and an abstract base's method |
| `findings/q20d_bind_default`, `q23b_method_moved_split`, `q23c_method_value_as_function_type`; `p/q/q20`, `q23` | the same TypeError | the same | **C423, fixed below.** A generic method or function with a default, read as a value (`lit.make`, `new C().make`), moved into an interface-typed literal (`{ make: lit.make }`), or bound (`f.bind(null)`), where the generic function type or the interface leaves the defaulted parameter out. The forms without a default work |
| `p/q/q04`, `q04b`–`q04g` | the same TypeError | the same | **C424, pre-existing, → H29.** An object literal's generic method made inside an object literal's method (generic or not), or inside a generic function that such a method calls; no default needed (`q04f`, `q04g`) |
| `p/q/q24`, `q24b` | `Expected Pair<number, string>, got Pair<any, string>` | the same | **C425, pre-existing, → H29.** A generic arrow given for a method field, in a generic function, where the interface names that function's type parameter (`MakerOf<U>`); no default needed (`arrow-plain`). The same with a method (`method-default`) works |
| `p/q/q06`, `q06b` | PTS1001 `using a (object1, …) => value as a (object1, value) => value, which passes fewer arguments` | the same | **C426, pre-existing, → H29** (E09's family). An object literal's generic method with a `this` parameter behind an interface; no default needed (`q06b`) |
| `p/q/q17b` | PTS1001 `using a A as a {make(value): value}` | the same | **C427, pre-existing, → H29.** An abstract class's instance where an interface goes; no default anywhere |
| `p/q/q20b`; parent `x/u1` | PTS1001 `converting ((number, given) => string) \| undefined to ((number) => string) \| undefined` | the same | **C428, pre-existing, → H29.** A function value that takes other parameters (a default, or fewer: `u1`) where a union of a function type goes. An honest diagnostic; outside H17b's scope, which is methods behind interfaces and bases |
| `p/q/q25` | the same TypeError | the same | **C429, pre-existing, → H29.** An object literal's generic method whose parameter is wider (`n: number \| string`) than the interface's (`n: number`); no default needed (`wide`) |
| `p/q/q27`, `q27b` | PTS1001 `using a Box as a Box`, `using a C as a {make(number): Box}` | the same | **C430, pre-existing, → H29.** A generic method where an interface's method that isn't generic goes; no default needed (`q27b`) |
| `p/r/r01`–`r03`, `r05`, `r06` | PTS1001 `using a Uint8Array as a {slice(number, number): Uint8Array}` (also `Date`, `RegExp`, `Float64Array`) | the same | **C431, pre-existing, → H29.** A built-in class's object where an interface goes; no default needed |
| `p/q/q07`, `q07b` | `f.call(lit, 3) as Box<unknown> as Box<number>` throws | the same | Intentional: C212 (D-194, a checked cast between instances). The probes' later lines (`bind`, a method value) match Node on the fix (parent `x/q07x_bind_this`, the same as Node on both builds) |
| `p/s/s10` (`.par`, pts-only) | `true true 19200 23400` | n/a | Its `.par` results equal its sequential ones; the same on the fix |
| `p/s/s_default_params_*` | the H17b tests under the sanitize profile | n/a | No report: these are the runs the reviewer was making when its session ended |
| the other probes | the same as Node | | No finding |

## C422 and C423: causes and fixes

**C422.** `fitsInstance` takes an instance for a call's signature only where the instance-table entry can pass the call's arguments as they are, with flags (`adaptsParamsAs` without conversions). `providesMethod` and `adaptsParams` also accept a conversion: a `T | undefined` argument for a default (`maybePassed`), an `any` argument (a checked conversion), a rest parameter the signature doesn't declare (an empty array). With such a conversion the instance didn't fit, so the entry stayed NULL, the call took the erased copy, and its `Box<any>` failed the result's check. Before H17b the class forms were PTS1001, so for classes this is a regression of H17b.

The fix: `fittedInstance` (`adapted_methods.go`) gives what an entry calls. That is the instance itself where it fits as before; otherwise, where `adaptsParams` accepts the signature and the result is covariant, an `instanceAdapter`. The adapter is a function that takes the instance's `this` (for a method) and the call's parameters and calls the instance with `adaptedArguments`. For an instance of a generic arrow or an object literal's method it runs with the erased copy's closure, as the instance does (D-190). It is made in the instance's trial and dropped with it. `specializeMethod` (class and abstract methods) and `specializeValue` (literals' methods, arrows, function values) use it, and `tryInstance` takes what `fits` returns. `instanceAdapters` maps each adapter to its instance, so a descriptor hit (`useListedInstance`) records the instance's use as before.

**C423.** A method value, a method moved into a literal, and `bind` wrap the generic function in a closure whose forwarder makes the wrapped call for a demand's signature (D-194). `valueForward` and `methodForward` made it only where the wrapped function takes the demand's parameters as they are (`takesAs`). The adapter around the wrapper (the value's parameters aren't the function type's) makes an inner demand whose signature leaves the default out, so neither forwarded it. The fix: `valueForward` hands such a demand to `adaptedForward`, and `methodForward` calls the method with `adaptedArguments` of the demand's parameters.

## RED and GREEN

New tests, Node 24's output inline:

| test | on `8ef1ea442` (`/tmp/h17b-snap2`) | on the fix |
|---|---|---|
| `run/default_params_generic_adapted_arguments.pts` (C422: a class's default and optional parameter, an object literal's default, a generic arrow's default for a method, each with an undefined, a given and a maybe-undefined argument and a second type argument; an abstract base; generic arrow and function values; `any`; undeclared rest parameters, also on an abstract base; a literal's method whose interface names the outer function's type parameter) | 26 lines `threw Expected Box<number>, got Box<any>` (or `Box<string>`); the last two lines, a guard, as Node | Node's 28 lines |
| `run/default_params_generic_method_values.pts` (C423: method values of a literal, an optional parameter and a class, read where a generic function type goes and moved into an interface-typed literal; `bind`) | 8 lines threw; the plain forms and `bind` to a function type that keeps the optional parameter as Node | Node's 12 lines |
| `run/default_params_nongeneric_adaptations.pts` (guards for review 2's surviving mutants m24, m28 and m34: undeclared rest parameters after required, optional and defaulted ones; defaults behind `any` and `number \| undefined`; overrides with defaults and covariant results) | Node's 12 lines (a guard, not a RED) | Node's 12 lines |

Focused, on the working tree: `GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 ./pts/tests/ -run '^(TestRun|TestRunMatchesNode|TestErrors)$/^default_param.*$'`, exit 0, **30 pass / 2 skip / 0 fail** (the skips: `default_params_interfaces_par` and `default_parameters_integers` have no Node twin, as before).

The previous session's replay of every probe of reviews 1 and 2 on the fix (133 programs; `h17b-r2fix/replay/compare.txt`): 25 changed and now print Node's output; 10 changed only by the replay script's `build-exit=` line (PTS1001 on both); `d02` changed only by the reviewer's `threads=` lines (the same as Node); 92 print what they printed on `8ef1ea442` (62 of them Node's output); 5, the reviewer's copies of H17b tests for its sanitize runs, have no recorded candidate output. No probe that matched Node before differs now.

## The reproducer's matrix

The 2026-12-11 `reproducer` died before its report, but its generated matrix had finished on `8ef1ea442` and the base (`h17b-r3/repro/matrix/summary-8ef1ea442.txt`): holder (a class through an interface or a type alias, an object literal through an interface, a generic arrow value, a generic function declaration value, an abstract and a concrete base override, a method value of a literal or a class, a method moved into a literal from a literal or a class, `bind`) × the expected parameter (`T | undefined` required, `any`, `tag?` against `string | undefined`, an undeclared rest parameter, an undeclared defaulted parameter, the same required type with a default) × generic or not × call arguments: 384 cells. On `8ef1ea442`: **226 OK, 158 TYPEERR** (every TYPEERR the `Box<any>` TypeError of a generic case); the base: 144 OK, 112 PTS1001, 128 TYPEERR. 39 cells are regressions of H17b (PTS1001 on the base, TYPEERR on `8ef1ea442`), 13 each for the class through an interface, the class through an alias and the concrete override, with `T | undefined`, `any`, `tag?` or an undeclared rest. Its replay on the fix (`CAND_HOME=/tmp/h17b-snap3 NOBASE=1 ./replay.sh 4`, the base's outputs kept; `summary-fix.txt`): **384 OK of 384**. Archive: [h17b-review2-matrix.tar.gz](h17b-review2-matrix.tar.gz) (generator, classifier, the 144 programs with their outputs on the fix, `8ef1ea442`'s run in `results-8ef1ea442.tsv`, Node and the base).

## Mutants

Built with `go test -c -overlay` against the snapshot `/tmp/h17b-snap3`, each run on `TestRun` and `TestErrors`' `default_param*` subtests (17), two at a time with two CPUs each (`h17b-r3/mkmut.py`, `mut.sh`; each mutant's `mutant.diff` and `test.log` in the parent archive). The fix's own mutants:

| mutant | what it undoes | result |
|---|---|---|
| f1 | `fittedInstance` never makes an adapter | fails `default_params_generic_adapted_arguments` |
| f2 | `useListedInstance` doesn't map an adapter to its instance | passes every test; fails the new unit test `TestADescriptorHitOnAnAdapterUsesItsInstance` (`pts/lower/narrowing_test.go`: `used=false`). It only changes which pairings a delayed failure in such an instance blames |
| f3 | `valueForward` doesn't hand a demand of other parameters to `adaptedForward` | fails `default_params_generic_method_values` |
| f4 | `methodForward` doesn't adapt | fails `default_params_generic_method_values` |
| f5 | `specializeValue` takes only an instance that fits as it is | fails `default_params_generic_adapted_arguments` |
| f6 | `specializeMethod` the same | fails `default_params_generic_adapted_arguments` |
| f7 | an adapter of a closure's instance doesn't run with the erased copy's closure | fails `default_params_generic_adapted_arguments` |

Review 2's mutants that survived the H17b tests on `8ef1ea442`, applied to the snapshot (its `mutant.diff`s):

| mutant | what it undoes | result |
|---|---|---|
| m03 | an adapted literal method's type isn't instantiated with the outer function's type arguments | fails `default_params_generic_adapted_arguments` (its `outer` lines) |
| m24 | an override with a default must return the base's result type exactly to start a slot of its own | fails `default_params_nongeneric_adaptations` |
| m28 | a rest parameter the signature doesn't declare isn't accepted | fails `default_params_nongeneric_adaptations` and `default_params_generic_adapted_arguments` |
| m34 | an `any` parameter doesn't take a default's argument | fails the same two |
| m01 | `literalMethodForward` makes no inner demand by name | passes: in every test a demand by name reaches the literal's closure too, so the instance exists anyway (C416's code; left for review 3) |
| m05 | `ir` walks leave out `InstanceCall.This` | passes: `This` is always the adapter's own `this` parameter, which no walk needs (C416's code; left for review 3) |
| m07 | `functionAsMethod`'s forwarder always adapts | passes, and now can't differ: with the fix `valueForward` hands a demand of other parameters to `adaptedForward` itself, so the forwarder's own branch was redundant. Removed (`closures.go`): the forwarder is `valueForward` |
| m10 | shapes get no variants | passes: the call falls back to D-078's adapter, which gives the same values (review 2's `p/m/m10a`, the same as Node); only the typed path is lost |
| m12 | `cgen` ignores variant keys | passes, the same way (`p/m/m12a`, the same as Node; its C finds no variant) |

## emit-c sweep

`8ef1ea442`'s CLI (`/tmp/h17b-snap2`) against the fix's (`/tmp/h17b-snap3`), every tracked `.pts` under `pts/tests/{run,corpus,errors,stress}` and `docs`, and the three new tests (1,976 files; C, stderr and exit code; `h17b-r3/sweep/one.sh`, 4 jobs): **1,974 same, 2 changed**, the two new RED tests: both compile on both builds; on the fix their instance tables hold adapters (`pts_fn_AnyDefault_make_number_adapted`, …) and their wrappers list instances (382 and 136 diff lines). `default_params_nongeneric_adaptations.pts` is the same on both, as its lines are. No program on main gets other C.

## Suite on the fix

Snapshot `/tmp/h17b-snap3`: a worktree of `ed0fd1170` with the fix's files copied in and the third-party directories linked, after `make build`; each code and test file compared equal to the commit's. 58,464 hashed files (`.git`, `_build` and `third_party` left out) were identical before and after the run. It ran 12:02:53–12:26:15 on 2026-12-12, beside review 3 in the same snapshot (read-only).

```sh
pgrep -x p || echo "no hung p"
GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 -timeout 40m ./pts/... ./cmd/pts/
```

Exit 0, stderr empty, Node v24.21.0: **7,040 pass / 418 skip / 0 fail**, ten packages PASS (`cmd/pts`, `cgen`, `check`, `diagnostic`, `driver`, `frontend`, `lower`, `lsp`, `tests`, `toolchain`). The seven new passes: the three tests under `TestRun` and `TestRunMatchesNode`, and `TestADescriptorHitOnAnAdapterUsesItsInstance`. Corpus (`TestCorpusMatchesNode` at two path segments): **264 / 36**. Also on the snapshot: the focused selection `-run '^(TestRun|TestRunMatchesNode|TestErrors)$/^(default_.*|optional_.*|generic_.*|.*interface.*|.*override.*|.*abstract.*|.*literal.*|.*object.*|.*shape.*|.*bind.*|.*method.*)$'`, **1,152 pass / 133 skip / 0 fail**; `go test -count=1 ./pts/lower/... ./pts/ir/... ./pts/cgen/... ./pts/driver/...`, ok. CI: pending.

## Next

Review 3 (a fresh `reviewer`, started 2026-12-12 on `/tmp/h17b-snap3`) with this file, the archives and the gate: H17b's scope, C416's and C422/C423's fixes, no regression against `8ef1ea442`, the triage of C424–C431, the sanitize runs review 2 didn't finish.
