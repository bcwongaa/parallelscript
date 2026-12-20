# H18 reproducer report

2026-12-13, the named `reproducer` (claude-opus-5-5) of the interrupted H18 session, in an isolated worktree on `1f269814c5`. Its parent session ended before reading the report; the next session recovered it verbatim from the session transcript. Probes: `h18-reproducer-probes.tar.gz` (no binaries, caches or keys). Its tests are in `pts/tests/spec_parse_test.go` (D-242 changes noted in `h18.md`).

---

The detector tests fail against HEAD's regex where they should, and nothing crashes. Of the 31 skipped programs, 30 behave as their labels say. One is stale: `oop/private_fields_wallet.pts` is labelled `unsupported` but now builds and prints exactly what Node prints.

Worktree test file (uncommitted): `/home/bryan/projects/parallelscript/.claude/worktrees/agent-a9f9e911608483545/pts/tests/spec_parse_test.go`. The diff is also at `/tmp/h18-repro2/spec_parse_test.diff`. Probes are in `/tmp/h18-reproducer-probes.tar.gz` (no binaries, no cache, no keys), and `/tmp/h18-repro2/DONE` is touched.

**Don't commit the `pts/third_party/*` type changes in that worktree.** They are the submodule symlinks I needed to build.

## 1. Detector tests (RED against HEAD)

Command: `go test ./pts/tests/ -run 'TestFeatureWords|TestParallelScriptFeatures|TestPtsFeatures|TestOrdinaryTypeScript|TestPreludeNames|TestEveryCorpusProgram|TestNodeCopy|TestParViewBeside' -count=1 -v`. It exits 1, with 36 failing and 321 passing subtests. The script is `scripts/red.sh` and the output is `red-run.txt`.

- **`TestFeatureWordsOutsideFeaturesArePlainTypeScript`**: 17 fail, 3 pass.
  - Fail: a string element (lcs_diff, word_search_puzzle), strings in a tuple (debounce_throttle_clock), a template literal (spell_suggest), an object key after a comma (memento_game_save), a pts: module named in a string, casts written in strings, a regular expression.
  - Also fail: `parallel` as a variable, a parameter, an imported name, a property, a label; `par` as the program's own property and object key; `int` as the program's own type, a type parameter, a variable after a comma.
  - Pass: comments, Node's pts: modules, Node's pts: module in `export * from`.
- **`TestParallelScriptFeaturesAreFoundInEverySyntacticPosition`**: 10 fail, 17 pass.
  - Fail: `type X = int`, a type parameter's default, `readonly int[]`, `satisfies u8`, a function type's result, a tuple's first element type, `["par"]` element access, a number type after a URL on its line, a number type after a regex ending in `//` on its line, a `.par` between strings that look like a comment.
  - Pass: `parallel e`, `parallel for`, `parallel(task)`, `parallel` as a value, the shorthand `{ parallel }`, `.par`, `?.par`, `.par` inside a template, `as int`, `x: i32`, `Array<u8>`, and every pts:sync form, including `export *`, `import()`, `import type` and `declare module`.
- **`TestEveryCorpusProgramIsPlainTypeScript`** (new; this is what enforces the V02 comparisons): 6 fail, 294 pass. The six are lcs_diff, debounce_throttle_clock, memo_fib_paths, memento_game_save, spell_suggest and word_search_puzzle.
- **`TestNodeCopyRenamesOnlyModuleSpecifiers`** (new, next to the detector): 3 fail, 1 pass. `nodeModuleSource` also rewrites ordinary strings. `"pts:path"` becomes `"node:path"`, `"pts:sync"` becomes `"node:"`, and `"copied from './notes.pts'"` gets `.mts`. Once detection reads syntax, a program with `"pts:sync"` in a string would be compared and fail only because Node's copy changed. No program in the tree hits this today.
- **`TestPreludeNamesOutsideTheirShadowingScopeAreParallelScript`** (4 pass) and **`TestParViewBesideTheProgramsOwnParIsParallelScript`** (2 pass) pass at HEAD. They guard the new detector:
  - The dead reproducer's prototype collected declared names across the whole module, so it failed all 4 scope cases (`proto-old-run.txt`).
  - A parser-only detector can't settle the mixed `.par` case, e.g. `class Pair { par = 4 }` next to `[1,2].par.sum()`. My parser prototype fails both subtests.

## Prototypes showing the cases can be decided

Both swap the harness functions in through a `go build -overlay`, so no repo file changes.

- **Parser plus binder** (`proto/zz_h18proto_test.go`): checks scopes through the binder's locals and decides `.par` by whether the module declares a `par` member. It passes all of the above except `TestParViewBeside`. It also includes a specifier-only Node-copy rewrite, which matches the regex rewrite on all 1,383 plain modules in the tree.
- **Checker-based** (`proto-checker/zz_h18checker_test.go`): uses `frontend.Load` and asks whether a symbol is declared in `ptslib:///` (the same pattern as `frontend.usesParallelView`). **All 368 subtests are green.**
- **Audit over 1,494 programs** (run/, docs/examples, corpus): the regex, parser and checker detectors all agree except on the same 7 programs (`checker-audit.txt`, `audit/out.txt`). No program has syntax errors, and joining modules versus checking them one by one makes no difference across the 16 multi-module programs. The checker version took 72 s with 3 parallel jobs.

## 2. Execution census (HEAD, Node 24.21.0, TZ=America/New_York)

No crashes anywhere: no PTS9001, no panic, no clang error, no signal, no timeout. Every unsupported build exits 1 with PTS1001 lines only. `emit-c` run three times from the program's directory gives byte-identical output, and `build` gives the same output. Diagnostics are not sorted by line (floyd shows 67 before 58), but the order is stable.

**`unsupported`** — first PTS1001 line, with my suggested `// error:` substring:

| program | first PTS1001 line (message) | suggested substring |
|---|---|---|
| algorithms/floyd_warshall_paths | a tuple's elements at an index that isn't a constant are not supported yet | `PTS1001: a tuple's elements at an index that isn't a constant` |
| algorithms/matrix_chain_order | recursive tuple types ([Tree, Tree]) are not supported yet | `PTS1001: recursive tuple types ([Tree, Tree])` |
| algorithms/permutations_subsets | spread arguments of `splice` are not supported yet | `PTS1001: spread arguments of \`splice\`` |
| data/mini_query_engine | object types with an index signature and methods, optional properties or properties of other types (Employee) are not supported yet | that text through `(Employee)` |
| data/record_entries_transform | spreading a Record<string, number> into an object is not supported yet | `PTS1001: spreading a Record<string, number> into an object` |
| errors/builtin_error_sources | values of type ErrorConstructor are not supported yet | `PTS1001: values of type ErrorConstructor` |
| errors/setter_validation_thermostat | `err.constructor` is not supported yet | `PTS1001: \`err.constructor\`` |
| functional/call_apply_bind | `apply` with arguments that are neither an array literal nor a tuple is not supported yet | that text up to "tuple" |
| functional/collection_utils | `Object.fromEntries` of a value is not supported yet | `PTS1001: \`Object.fromEntries\` of a value` |
| functional/expr_tree_fold | values of type Math are not supported yet | `PTS1001: values of type Math` |
| functional/memo_fib_paths | calling a {hits: () => number; size: () => number} is not supported yet | `PTS1001: calling a {hits: () => number; size: () => number}` |
| functional/memo_selectors | converting {label: string; recomputations: () => number} to (…) => … is not supported yet | `PTS1001: calling a {label: string; recomputations: () => number}` |
| functional/parser_combinators | converting {at: string; expected: string; ok: boolean} \| {ok: boolean; rest: string; value: boolean} to {…value: boolean \| number \| string} is not supported yet | that text through the first `to` |
| functional/tagged_templates | object types with … (TemplateStringsArray) are not supported yet | `(TemplateStringsArray)` |
| functional/trampoline_recursion | recursive function types (() => Thunk<any>) are not supported yet | `PTS1001: recursive function types (() => Thunk<any>)` |
| functional/validator_factories | converting (number) => number to {label: string} is not supported yet | `PTS1001: calling a {label: string}` |
| oop/ecs_game_loop | values of type ComponentClass<Position> are not supported yet | `PTS1001: values of type ComponentClass<Position>` |
| oop/plugin_system | optional methods and accessors (`setup?` in Plugin) are not supported yet | that text through `Plugin)` |
| oop/super_chain | using a `{body: string; headers: {}; status: number}` as a `{body: string; headers: Record<string, string>; status: number}`, whose `headers` it doesn't provide with the same types, is not supported yet | that text through the second backticked type |
| oop/tostring_inspection | `Object.prototype.toString` is not supported yet | `PTS1001: \`Object.prototype.toString\`` |
| text/json_pretty_printer | destructuring a [string, boolean] \| [string, null] with an array pattern is not supported yet | that text up to "pattern" |
| text/log_summary | spreading a {user: string} \| {} into an object is not supported yet | `PTS1001: spreading a {user: string} \| {} into an object` |
| **oop/private_fields_wallet** | **builds, exits 0, stdout byte-equal to Node, same 3 times** | unskip it and compare with Node |

Five skip labels paraphrase rather than quote any diagnostic, so they can't be used as substrings: parser_combinators, memo_selectors, validator_factories, super_chain, and expr_tree_fold (whose label adds "(`Math[fn](a)`…)"). Several programs report more PTS1001 kinds than their label names: call_apply_bind (4), memo_selectors (4), ecs_game_loop (4), expr_tree_fold (3), collection_utils, setter_validation_thermostat, trampoline_recursion and validator_factories (2 each). Full lists are in `labels.txt` and `diagnostics/`.

**`by design`** — all build, and stdout, stderr and exit code are identical across 3 runs. The programs use no timers, clocks or randomness. Node exits 0 for all of them.

| program | PTS exit | how PTS differs from Node |
|---|---|---|
| data/matrix_transpose_table | 1 | stdout is Node's first 25 of 31 lines. stderr: `Uncaught RangeError: Array index 1 is out of range (length 1)…` |
| errors/exhaustive_switch_never | 1 | empty stdout (Node: 16 lines). stderr: `Uncaught TypeError: Expected (…)[], got Array` |
| oop/tournament_bracket | 1 | empty stdout (Node: 31 lines). stderr: `Uncaught TypeError: Expected Team, got null` |
| errors/error_report_formatter | 0 | `TimeoutError:` prints as `Error:` (3 lines); also `HttpError [ 'status', 'name' ]` prints as `[ 'status' ]` |
| errors/validation_error_hierarchy | 0 | line 18: `[ 'code', 'name', 'field', 'value' ]` prints as `[ 'code', 'field', 'value' ]` |
| functional/middleware_chain | 0 | 3 requests get `500 internal: Object has no property 'authorization'…`; the log gains "saw RangeError" lines |
| functional/event_emitter_unsub | 0 | handlers aren't removed (`offMsg: false`, 23 lines against Node's 20) |
| text/printf_format | 0 | line 13: `false Array index 1 is out of range…` instead of `true missing argument for %d` |

When pinning, use only the `Uncaught …` first line of stderr. The stack-trace paths depend on the directory the build ran from.

## 3. The 7 programs the detectors disagree on

The five V02 programs and run/parallel_identifier print byte-equal stdout and the same exit code (0) as Node, both through the census and through the harness's own `assertMatchesNode`:
- At HEAD they are SKIP "uses ParallelScript features".
- With the prototype overlay they PASS (`harness/`).

memo_fib_paths stays skipped as `unsupported`.

The whole `TestCorpusMatchesNode` with the prototype detector and rewrite: **269 pass, 31 skip, 0 fail**. All 31 skips come from `// skip:` lines and none from feature detection (`harness/proto-full-corpus.txt`).

## Surprises and decisions for you

1. **private_fields_wallet is stale.** H10b's `#f in o` work (1cce8a08ce, 8539bd6d40) fixed it. Counts based on execution would be 270 Node-identical, 8 by design, 22 unsupported, 0 crashes. The labels still say 269/8/23/0.
2. **Five labels don't match their diagnostics**, as listed above. error_report_formatter's label also leaves out its second D-068 symptom (the `name` key).
3. **The Node-copy rewrite** needs to move from regex to syntax together with the detector (see `TestNodeCopyRenamesOnlyModuleSpecifiers`).
4. **`.par` next to a `par` of the program's own** can't be decided from syntax alone. You can take the checker approach (exact, about 0.15 s of CPU per program), or keep the member heuristic and let `TestParViewBeside` fail as a documented limit. Either way, a wrong "plain" verdict shows up as a failed comparison, while a wrong "PTS" verdict is a silent skip.
5. **Parsing modules one at a time:** a program whose `par` member is declared in a helper module would be called PTS there. Joining the modules or using the checker avoids this.
