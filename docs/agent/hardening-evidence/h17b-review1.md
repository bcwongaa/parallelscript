# H17b review 1: recovered probes, parent triage and the C416 fix

2026-12-11, claude-opus-5-5. Review 1 of `0da62a380` was started on 2026-12-10 (a `reviewer` in the read-only worktree `/tmp/h17b-review1`, the base `5fd646393` in `/tmp/h17b-review-base`). The session ended before it returned a verdict, so there is **no review 1 report** and nothing here is a reviewer's READY. A reviewer doesn't outlive its session. What survived is its probe directory, `/tmp/h17b-review1-out`: 52 programs, each with its outputs on the candidate, the base and Node 24 (`bin/run.sh`). Archive: [h17b-review1-probes.tar.gz](h17b-review1-probes.tar.gz), binaries and build caches left out. The parent's artifacts are in [h17b-review1-parent.tar.gz](h17b-review1-parent.tar.gz) (`h17b-f1/`).

The parent read every probe whose candidate output differs from Node, re-ran the ones it cites, and decided each lead below. Review 2, a fresh `reviewer`, gets this file, both archives and the new commit.

## Leads the probes raise

| probes | on `0da62a380` | base `5fd646393` | decision |
|---|---|---|---|
| `p2/f1/f1a`–`f1d`, `f1g`; `p/c/c01`, `c01b`, `c01f`, `c01g` | `Uncaught TypeError: Expected Box<number>, got Box<any>` | the same, or PTS1001 | **C416, in scope, fixed below.** An object literal's generic method with a default or an optional parameter, given where an interface's or a shape's generic method takes the argument as required or doesn't declare it: an optional parameter, a default, a shape alias, a factory's result, a nested property, a parameter, an array of literals |
| `p2/f1/f1f` | the same TypeError | the same | **C416, fixed below**: a generic arrow with a default given for a method field (`{ make: <T>(x: T, tag = "") => … }`, also `{ make: short }`); a generic method filling a function-typed property |
| `p2/f1/f1e`; parent `e1`–`e4` | `Expected string, got number` | the same | **C417, pre-existing, → H29.** `const copy: I = { ...raw }`, where `raw` is a literal with a method, copies `raw.make` by a dynamic read (a method value bound to `raw`) and converts it to the field's type `(this, …) => …`. The adapter passes `this` as the first argument, so every argument is off by one. No default is needed (`e4`: `m(a: number)` gives `Expected number, got Object`; `e2`, generic, gives `Box<any>`) |
| parent `anyx`, `anyx2` | `dyn.m(2, "x")` gives `d2` (Node `x2`) | the same for the literal | **C418, pre-existing, → H29.** A literal typed as an interface is built in the interface's shape, so a call through `any` with an argument for a defaulted parameter the interface doesn't declare loses it: the shape's entry drops it. A class instance keeps it (`c3 y4`) |
| `p/a/a06b`, `a06` (lines 10, 13) | PTS1001 `using a {m: (number) => string} as a {m(number): string}` | the same | **C419, pre-existing, → H29.** A function-typed property (an arrow or a function expression) where an interface's method goes is refused, even with the same parameters (`a06b` line 3) |
| `p/b/b05b`, `b05` | PTS1001 `using a B as a {get(number): Animal}` | the same | **C420, pre-existing, → H29.** A class whose method returns a subclass (`Dog`) of the interface's result (`Animal`) doesn't provide it. The same override without an interface works (`b05c`, the same as Node) |
| `p/d/d01b`; the last column of `p/d/d01` | `a.m === a.m` through `any` is `false` | the same | **C421, pre-existing, → H22.** Each method read through `any` binds a new function |
| `p/a/a09`, `a09b` | `i.m("str")` through `m(a: any)` throws TypeError | `a09b` the same | Intentional: a checked `any` boundary (D-070). The class's `m(a: number = 5)` gets a string, and the direct call `new C().m(s)` throws the same TypeError on the base |
| `p/a/a08b` | `Expected {m(number, given): string}, got Object` | the same | Pre-existing, outside H17b: a JSON-parsed object with an assigned function, used as an interface whose method has an optional parameter |
| `p/b/b09` | PTS1001 `overriding B.m with other parameter or result types` | PTS1001 | Intentional: the reverse direction, an override that drops a default (D-241) |
| `p/a/a02`, `a05`; `p/b/b06`, `b10` | PTS1001: optional interface methods, element-access calls; local classes; `super.v` on an accessor; `super.s` in a static method | PTS1001 | Pre-existing honest diagnostics for features listed as unsupported (H29's list); not H17b |
| `p2/f1/f1h` | TS2683 | TS2683 | tsc rejects `this` in a literal's parameter default without a `this` type; Node strips types and runs it. Not a PTS difference |
| `p/d/d02` | `expected 201892072` at 1 and 4 threads, no mismatch | n/a | The same as Node. Its recorded output differs only by the reviewer's `threads=` lines |
| the other 25 | the same as Node | 21 PTS1001, 4 the same | No finding |

## C416: the cause and the fix

An object literal's generic method is recorded as an erased value that demands by name reach (D-191, `generic.field`), so the interface call's demand made its instance (`make_number`), and the closure's table listed it. That closure isn't what the literal holds: its parameters differ from the field's, so `methods.go` gave the field an `adapt` closure. That adapter's forwarder (H17b's `adaptedForward`) had no name, so no by-name demand reached it, and `addForwarder` had already dropped it, because the method is lowered under `l.subst = l.erasing(…)`. The interface call found no instance on the adapter (`pts_method_instance_find` reads the field's closure) and took the erased copy. A generic arrow given for a method field (`functionAsMethod`) forwarded through `valueForward`, which takes only the same parameters (`takesAs`).

The fix (D-241 amended, SPEC 9.154):

- `methods.go`: a recorded generic literal method whose parameters differ from its field's is adapted by `adaptLiteralMethod` (`adapted_methods.go`). It lowers the adapter under the method's outer substitution, so the forwarder is recorded. For a method field the forwarder is by name (`literalMethodForward`, `forwarding.go`): its instance calls the wrapped closure's own instance by the method's name, on the adapter's `this`, and that closure's table entry adapts the flags (`fitsInstance`, `instanceArguments`). It makes an inner demand by name, so the instance exists. Otherwise it calls the closure with `adaptedArguments` and checks the result. For a function-typed property, the forwarder is `adaptedForward`.
- `ir.InstanceCall.This` (walk, print, the effect order, `cgen`'s `instanceCall`): a closure's instance by name, called on an explicit object (`pts_instance_find(closure, name, signature)`, then `(closure, this, args…)`).
- `adaptedForward` adapts only the arguments after a method adapter's `this`.
- `functionAsMethod`: where the value's parameters aren't the demand's, the forwarder uses `adaptedForward` instead of `valueForward`.

## RED and GREEN

New test `pts/tests/run/default_params_literal_generic_methods.pts` (17 lines of Node 24's output): on `0da62a380`'s CLI (`/tmp/h17b-snap`), `Uncaught TypeError: Expected Box<number>, got Box<any>` at its first typed call, exit 1. On the fix it prints Node's lines, also at `PTS_THREADS=1` and `4`.

Five mutants of the fix, built with `go build -overlay` (`h17b-f1/mut/*/mutant.diff`, with their outputs): each fails the new test with the `Box<any>` TypeError.

| mutant | what it undoes | lines that differ from Node |
|---|---|---|
| m1 | `functionAsMethod` always uses `valueForward` | 6 |
| m2 | the adapter lowered under the erasing substitution (the forwarder dropped) | 18 |
| m3 | only method fields use `adaptLiteralMethod` (function-typed properties keep `adapt`) | 3 |
| m4 | `adaptedForward` adapts `fn.Params` including a method adapter's `this` | 6 |
| m5 | no `adaptLiteralMethod` at all | 18 |

Review 1's probes, replayed on the fix (`h17b-f1/replay.sh`, `replay1.txt`): every C416 probe now matches Node (`f1a`–`f1d`, `f1f`, `f1g`, `c01`, `c01b`, `c01f`, `c01g`). Every other probe's output is byte for byte the same as on `0da62a380` (and `d02` matches Node).

- `go test -count=1 ./pts/lower/... ./pts/driver/... ./pts/cgen/... ./pts/ir/...`: ok.
- Focused: `GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 ./pts/tests/ -run '^(TestRun|TestRunMatchesNode|TestErrors)$/^(default_.*|optional_.*|generic_.*|.*interface.*|.*override.*|.*abstract.*|.*literal.*|.*object.*|.*shape.*)$'`: exit 0, **1,106 pass / 122 skip / 0 fail**.
- emit-c sweep, `0da62a380`'s CLI against the fix, every tracked `.pts` under `pts/tests/{run,corpus,errors,stress}` and `docs` (1,972 files; C, stderr and exit code; `h17b-f1/sweep/one.sh`, 4 jobs): **1,971 same, 1 changed**, `corpus/functional/transducers.pts`. That one is C85: in eight runs, each CLI prints the same two C files (`293c…` once, `728c…` seven times).

## Next

A four-job suite on the fix's commit, then review 2: a fresh `reviewer` with this file, both archives and the review gate: H17b's scope, C416's fix, no regression against `0da62a380`.
