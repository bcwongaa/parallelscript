# H17 reproducer report

Named `reproducer` subagent (claude-opus-5-5), 2026-12-09, in an isolated worktree on `91ae9eb4b` (HEAD then). Its report follows verbatim, apart from this header. Probe archive: `h17-reproducer-probes.tar.gz` (338 members, `MANIFEST.txt`, `replay.sh`; checked by the parent: no private keys, no binaries). The seven test files were copied out of the worktree uncommitted; the parent reruns their RED before the fix.

## Report

All six RED tests fail on HEAD (`91ae9eb4be`), and each fails for the reason it targets. The one guard test passes.

The defect has three separate causes:
1. **Interface and override checks** reject a method with a default where a required parameter is expected. This is a PTS1001.
2. **Generic instance lookup** does the same, but silently: the call falls back to the erased copy and fails at run time.
3. **C248**: a flag typed `boolean` reaches a call that wants a `given`, so typed generic calls fail. C250 is a knock-on effect of C248.

Callbacks already work.

**Worktree:** `.claude/worktrees/agent-a61920d2e88f3b77b`. Nothing is committed. Apart from the new tests, the only change is that the six `pts/third_party` submodules are now symlinks to the main repo (git shows them as `T`). I deleted the temporary probe command `cmd/h17probe` from the worktree; its source is in the archive.

### B. New tests (all in `pts/tests/run/`, expected output is Node 24's)

| File | What it locks | HEAD failure |
|---|---|---|
| `default_params_implement_interfaces.pts` | Grok's probe; `undefined` passed through a `string \| undefined` interface parameter takes the default; a default whose declared type includes undefined; optional parameter with no default; an extra defaulted parameter the interface lacks (left out); two defaults with the second optional in the interface; a default between required parameters; number and boolean defaults; a default reading `this` and an earlier parameter; an object default; no `implements` clause; mixed classes in one array; one method serving both an optional and a required interface; interface-to-interface conversion | 14 × PTS1001 `… whose label it doesn't provide with the same types` |
| `default_params_interface_positions.pts` | Conversions as a parameter, field, array literal and push, return value, union with null, Map value, conditional of two classes, after `instanceof`; interface extending interface; generic interface; generic class; generic method; generic method returning `Box<T>` (needs its instance, D-191); a method inherited from a base class; an unannotated object literal's own shape; a bound interface method | 16 × PTS1001, including `converting Other \| Sq to {label(string): string}` |
| `default_params_override_required_methods.pts` | An abstract method implemented with a default; a concrete method overridden with a default; an override that adds a defaulted parameter; an override calling `super`; an abstract class implementing an interface; three levels (`middle.f()` must dispatch to `C.f` with the argument left out); a generic base-class instance | 7 × PTS1001 `overriding X.m with other parameter or result types` |
| `default_params_generic_instances.pts` | A D-101 dispatched abstract generic method with a default; D-148 generic arrow and function declaration with a default | Run time: `n 7` then `TypeError: Expected Box<number>, got Box<any>` |
| `optional_before_rest_interface_calls.pts` (C248) | A non-generic baseline; the interface generic method with `maybe()`, no argument, a literal, `undefined`, a variable, and array elements; optional parameter without rest; a default; a D-148 value call; a D-101 dispatched call; a D-191 object-literal method; a call counter proving single evaluation | Run time: `TypeError: Expected Box<number[]>, got Box<any[]>` (the whole program fell back) |
| `optional_maybe_undefined_site_inside_a_trial.pts` (C250 without the rest parameter) | The by-name site inside a local arrow's trial | Prints `inner true`, then the TypeError instead of `value call 6` |
| `default_params_callbacks.pts` (**guard, passes on HEAD**) | Default-parameter callbacks, method values, `bind`, `forEach`/`sort`/`reduce`, a generic higher-order function, annotated literals and function properties | PASS; it must stay green after the fix |

The existing `errors/default_parameters_not_yet.pts` passes. It locks the reverse direction (a required method where the interface's parameter is optional, and an override that drops a default), which should stay a PTS1001.

### RED commands

```
cd <worktree>; GOMAXPROCS=2 go test -count=1 -p 1 -parallel 1 -timeout 40m ./pts/tests/ \
  -run '^(TestRun|TestRunMatchesNode)$/^(default_params_implement_interfaces|default_params_interface_positions|default_params_override_required_methods|default_params_generic_instances|optional_before_rest_interface_calls|optional_maybe_undefined_site_inside_a_trial|default_params_callbacks|generic_fallback_site_inside_a_trial)$' -v
```
- **Exit 1.** Each of the 6 RED tests shows `--- FAIL` under both TestRun and TestRunMatchesNode. `default_params_callbacks` shows PASS under both. `generic_fallback_site_inside_a_trial` shows SKIP (C250).
- `PTS_SMOKE_FILTER='(default_params_|optional_before_rest_interface_calls|optional_maybe_undefined_site_inside_a_trial)' PTS_SMOKE_MUTANTS=8 go test … -run '^(TestCompilerFailsCleanly|TestErrors)$/^(default_parameters_not_yet)?$'` → **exit 1**. TestCompilerFailsCleanly also fails on the C248 test: `compiles only by leaving out speculative instances that fail (C176)`, at `optional_before_rest_interface_calls.pts:40:27 converting boolean to given`. This is expected on HEAD and will clear with the C248 fix. TestErrors/default_parameters_not_yet passes.

### A. Matrix: 94 cases (Node outputs recorded for 93; `f5k` uses `.par.map`, so pts only)

| Family | OK | PTS1001 | WRONG (run-time TypeError) |
|---|---|---|---|
| f1 class implements interface (18) | 1 (interface optional + default) | 17 | – |
| f2 abstract / overrides / inheritance (10) | 1 (both have defaults) | 8 | 1 (f2j, D-101) |
| f3 interface extends / generics (6) | – | 6 | – |
| f4 conversion positions (9) | 1 (through `any`) | 8 | – |
| f5 callbacks (21) | 16 + 1 pts-only | 2 (interface method used as callback) | 2 (f5q/f5r, D-148 values) |
| f6 object literals / function properties (9) | 8 | 1 (unannotated literal shape) | – |
| f7 C248 (13) | 4 (non-generic, direct generic calls, evaluate-once check) | – | 9 |
| f8 C250 (4) | 1 (control with a literal argument) | – | 3 |
| f9 reverse direction (4) | 1 (callback) | 3 | – |
| **Total** | **34** | **45** | **15** |

There were no PTS9001s and no crashes. One case is out of scope: f1r, a rest parameter providing two required parameters (a D-057 neighbour), is also a PTS1001. f9c (a required `T | undefined` parameter where the interface has it optional) could be adapted like `adaptedArguments`' union branch, but that is optional.

### C. Root causes

1. **The interface check.** `objectCast` (`pts/lower/objects.go:1053`) calls `unprovided` (`:1754`), which calls `providesMethod` (`:1792`). The diagnostic is raised at `:1102`.
   - `methodParamTypes` (`:289`, flag appended at `:311`) adds an `ir.Given` after every optional or defaulted parameter, following D-055.
   - So `label(suffix = "sq")` becomes `(string, given)` while the interface method is `(string)`.
   - `providesMethod` only accepts a class method whose parameters are a prefix of the interface's. With the extra flag, `len(own.Func.Params) > len(method.Params)+1` is true and the check fails.
   - Shapes and other interfaces are compared with exact `slices.Equal`.
   - The same strict check feeds about ten other callers, which a fix must review one by one: `instances.go:835` (`passesAsIs`), `unions.go:456`, `union_objects.go:163/265`, `optional.go:200/338`, `classes.go:1116/1119`, `lower.go:3930`, `arrays.go:1156`.

2. **Interface calls look methods up by name at run time.** `interfaceCall` (`pts/cgen/classes.go:1046`) calls `pts_method_find(obj, site, "label")` and then calls the result with the interface's C signature. Today's "fewer parameters" support (`checks.go:470` `providesWithFewerParams`) relies on the C ABI ignoring extra arguments. That trick cannot cover a missing `given` argument, because the callee would read a garbage flag.
   - `pts_method_find_adapted_slow` (`pts/runtime/src/object.c:194`) already compares each method's `.signature` pointer and falls back to a per-(name, signature) adapter.
   - That adapter goes through the method's dynamic entry, which computes `given = argc > i && argv[i] != undefined`. That is JS-correct, but it boxes every argument.

3. **Overrides.** `linkOverrides` (`pts/lower/classes.go:523`, diagnostic at `:538`) requires `sameSignature` or `fitOverride` (`:558`). `fitOverride` only pads overrides that declare *fewer* parameters. Vtable slots are one signature per override chain (`ir.Method.Slot()`, `pts/ir/ir.go:452`).

4. **Generic instances (silent).** `fitsInstance` (`pts/lower/instances.go:1168`), used by `specializeMethod` (`:1151`) and `specializeValue` (`:912`), rejects an instance with extra `Given` flags.
   - The instance-table entry is left as NULL; `emitc/f2j.c` shows `{"make", &pts_check_1, NULL}`.
   - The call then takes the erased copy, whose `Box<any>` fails the result check.
   - There is no compile-time diagnostic: AllInstances lowers cleanly (see `probe_results.txt`).

5. **C248.** `maybePassed` (`pts/lower/unions.go:1014`, return at `:1024`) builds the flag as `ir.Unary{Not, IsNullish}`, which is typed boolean.
   - Direct calls don't care, since both are C `bool`.
   - `instanceCall`/`erasedArguments` (`instances.go:413`, convert at `:461`) and `keyedInstanceCall` (`:580-581`) bind the flag to a boolean local and `convert` it to `Given`. That raises `converting boolean to given` (`lower.go:1123`).
   - Under AllInstances this sends the whole program to the ValueInstances fallback, where the typed calls take erased copies and throw the TypeError.
   - Single evaluation is already guaranteed by `convertArguments`' `inTemporaries`; the call counters in f7l and f7m confirm it.
   - **C250** follows directly: the failing site inside a trial takes the trial back. Once the site lowers, `run/generic_fallback_site_inside_a_trial.pts` should be unskipped. Its expected output equals Node's (`inner 1` / `value call 6`).

### Recommended fix design

- **C248 (small, do first).** Give the maybe-passed flag a `given` type: either a tiny IR node such as `ir.Flag{X}` emitted as `X`, or pass `Given` parameters through unconverted in `erasedArguments` and `keyedInstanceCall`. Then unskip the C250 test.
- **Interfaces.** Add an adaptable-provides predicate alongside `providesMethod`: a match if `adaptedArguments` (`closures.go:703`) would succeed. That means always-passed parameters get `true` flags, `T | undefined` parameters use `maybePassed`, and parameters the interface lacks get `LeftOut` + `false`. Keep strict `providesMethod` for `passesAsIs`-style callers unless call sites become signature-aware.
  - **Preferred:** typed thunks per (class method, interface signature). Each calls the method virtually, so subclass overrides are honoured, with the adapted arguments. Register them in a per-type (name, signature) variant table, and switch every interface site of an affected (name, signature) to a signature-aware lookup that falls back to the existing dynamic adapter for objects whose class has no thunk. This also covers interface-to-interface conversions (f1q) and objects that came through `any`.
  - **Simpler but slower:** route only those sites through `pts_method_find_adapted` and the dynamic entry. Adapter results are never cached, so every call takes the slow path and boxes its arguments.
  - Unannotated literal shapes (f6e) need a copy with an adapted closure; `functionAsMethod`/`adaptSkipping` with skip=1 already exist.
- **Overrides.** When an override differs only by flags the slot always passes, or by extra trailing defaulted parameters, start a new vtable slot at the override, so calls typed as the subclass can leave the argument out. Fill the old slot in that class and its descendants with a thunk that virtually calls the new slot with `true`, or `LeftOut` + `false`.
- **Generics.** Let `fitsInstance` accept flag-only differences. Make the instance-table entry for `d.want` point to a closure-convention thunk around the instance, `(pts_closure*, [pts_object*,] params…)` passing `true`.
- **Risks:**
  - **Instance keys:** the same `Func` can be listed under two wants, one direct and one through a thunk. C176 narrowing (`leavesOut`) and D-199 trials (`trial.owns`) must drop or take back the thunk together with its instance.
  - **Site cache:** a variant index must fit the single-word relaxed-atomic `type | payload<<48` cache.
  - **GC:** thunks allocate nothing, so GC is unaffected unless shape copies are used.
  - **Regressions:** keep `errors/default_parameters_not_yet.pts` (reverse direction) and the callbacks guard green.

### Archive

`/tmp/h17-repro/h17-reproducer-probes.tar.gz` has **338 members** (333 files and 5 directories): the 94 matrix cases with their pts and Node outputs, the case sources, `summary.tsv`, `probe_results.txt`, `probe/main.go`, `emitc/f2j.c`, copies of the tests with their outputs, `red.log`, `smoke.log`, `build.log`, `MANIFEST.txt`, `replay.sh` and the helper scripts. `/tmp/h17-repro/DONE` has been touched.
