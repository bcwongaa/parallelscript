# H17a review 2: not ready

Delta review of `e68e1f0ed` (review 1's fixes) against `13c9f3a08`, slice base `be83630b5`, by a fresh `reviewer` subagent (claude-opus-5-5), 2026-12-09, in the worktree `/tmp/h17a-review2`. The session that ran it ended before it saved the report, so this record is rebuilt from the reviewer's `MANIFEST.txt` and probe archive (`h17a-review2-probes.tar.gz`, 300 entries, checked by the parent: no binaries, no private keys), and every finding was re-run by the parent on 2026-12-10. The parent's disposition follows each finding.

Builds the reviewer compared: `cand` (`e68e1f0ed`), `b13` (`e68e1f0ed` with `13c9f3a08`'s `pts/lower/instances.go` through `go build -overlay`, the only non-test code delta), `base` (`be83630b5`), `node` (Node v24.21.0, `--experimental-transform-types`), and `fixprobe` (`mut/fixprobe.diff`).

## Findings

### F1 (High) → C409: the rebuilt conditional is ill-typed when the present value's IR type isn't the instance's union parameter

`e68e1f0ed`'s `passedAsIs` (`pts/lower/instances.go:686`) rebuilt `maybePassed`'s conditional as `Conditional{Cond, LeftOut{want[i]}, present value}`. The present value keeps its own IR type (a `number`, a `boolean`, a string or an object), while `want[i]` is the instance's parameter type, here a union (`number | string`, `boolean | number`, `string | null`, `P | number`). The conditional's type is its `Then` branch's, so the call took the whole expression as already being the union and didn't convert the present value. The C shows it: `pts_value argument2 = (undef ? PTS_VALUE_UNDEFINED : pts_value_as_number(arg))` (`p/f1/union_T_silent_values.cand.c`).

- `p/f1/union_T_silent_values.pts`: present 2, 6, 7 and 10 where `T = number | string`. `cand` gives `null`, `false`, `true` and `"x"` (the numbers' bits read as a dynamic value); `b13` and Node give the numbers; `base` throws a TypeError.
- `p/f1/inferred_union_T.pts` (T inferred, a class behind the interface): `cand` prints `1 true boolean`, then crashes on a malformed value.
- `p/k/k04` (number), `k05` (boolean: crash `0x1`), `k18` (keyed and constant-key calls: 6 → `false`, 10 → the fallback value).
- `p/k/k06` (string), `k14` (`string | null`), `k17` (`P | number`): clang rejects the C, so the whole program falls back and the unrelated `victim` loses its instance.
- `p/e2`, `p/e3`: the reviewer's earlier attempt, re-run (crash `0x4`; C rejected and victim lost). `p/e3/allinst.c` and `*.h17probe2*.txt` hold clang's error and the fallback (`pts_method_instance_find` 3 → 0).
- The fix the reviewer probed, `mut/fixprobe.diff`: `Then: LeftOut{T: passed[i].Type()}`. With it `k04`–`k06`, `k14`, `k17`, `k18`, `f1/*`, `r1/*`, `g2`, `k01`, `k02`, `k12`, `k13`, `k16` and `e4` print Node's lines, and the C406 test prints its expect block.

**Parent:** confirmed. RED: the new `run/optional_type_parameter_present_union.pts` (the reviewer's families in one test: numbers whose bits are null, false, true and undefined; boolean, string, nullable and object present values; T inferred; keyed and constant-key calls; evaluation order; the victim) on `e68e1f0ed`'s CLI ends at its first instance call with `Uncaught TypeError: Expected Box<number>, got Box<any>` (exit 1), because clang rejected the C and the fallback lost the victim's instance. GREEN with the fix (the same one-line change as the reviewer's probe): the test prints Node 24's 21 lines. Fixed (D-240).

### F2 (Medium, test quality): the C406 test never passes a present value

`mut/m2_present_dropped.diff` drops the present value entirely (the argument is always left out). The mutant survives `run/optional_type_parameter_maybe_undefined.pts` and every `TestRun` (464 pass) and `TestRunMatchesNode` (434 pass) test named `optional_*`, `generic_*` or `default_params_*` (`mut/m2_focused*.log`). The same mutant gives `lit 0` where Node gives 4 (`mut/m2.k01_primitive_number.out`).

**Parent:** confirmed and fixed by the new test. The same mutant applied to the fixed `passedAsIs` (`go build -overlay`, `/tmp/h17a/r3/m2/`) fails `optional_type_parameter_present_union.pts` on its second line (`2 -> x string` where Node prints `2 -> 2 number`) and on nine more.

## Checked and fine (the reviewer's)

- `p/r1/{d1,d3,d4,d10,d11}`: review 1's F1 probes, `cand` equals Node.
- `p/k/k01`–`k03`, `k07`–`k13`, `k15` (the subclass part), `k16`: primitive, object, array, function, nested generic, `a?: T | undefined`, a default `a: T = x`, `T = number | undefined`, a subclass and an object union: `cand` equals Node, and the evaluation-order lines equal Node's in every `k` probe.
- `p/g/g1_par_optional_T.pts`: `.par` at `PTS_THREADS=4`, class, literal and keyed calls by name, equal to the sequential twin on Node.
- `p/g/g2_call_contexts.pts`: `?.`, a union receiver, a generic class, a rest after an optional T, `super`, static, override and `await`, equal to Node.
- `p/tests/h17probe2.txt`: the three overloaded tests fail at AllInstances only at their site; narrowed AllInstances keeps 1 lookup, ValueInstances alone keeps 0; the five entries removed from `needsNarrowing` compile at AllInstances alone.
- `p/tests/*.nonarrow.out`, `mut/nonarrow.diff`: with a `maxLowerings=1` mutant all three overloaded tests print `victim TypeError` (caught).
- `p/expect/*`: the new and edited tests' expect blocks equal Node 24's output.
- `p/tests/focused_run.log` (TestRun and TestRunMatchesNode on the touched tests), `p/tests/smoke_filtered.log` (TestCompilerFailsCleanly with `PTS_SMOKE_FILTER` on every `needsNarrowing` seed, 41 programs) and `p/tests/lower_driver.log` (`go test ./pts/lower/... ./pts/driver/...`): pass.

## Out of scope (pre-existing, `base` the same)

- `p/oos/yield_maybe_undefined.pts`: a `yield` resumed with undefined into `a?: T` throws `Expected number, got undefined`.
- `p/oos/iface_from_call_result.pts`: a call result of a literal type where the instance takes an interface throws a `Box<any>` TypeError. `k15`'s `ifc` lines are the same case (`base` and `b13` throw there too).

**Parent:** both reproduce on the fixed CLI exactly as on `base`. Recorded as C410 (the `yield`: D-194's checked primitive path, C205, checks a resumed value for an optional parameter as the instance's `number`, undefined included) and C411 (the call result: no optional argument involved), both → H29.

## Parent replay on the fix (2026-12-10)

Every probe with a recorded Node output (32) was run with the fixed CLI and compared byte for byte, exit code included: **29 equal Node**. The other three are `k15` (its `ifc` lines), `oos/iface_from_call_result` and `oos/yield_maybe_undefined`, whose outputs equal `cand`'s and, for the two `oos` probes, `base`'s.
