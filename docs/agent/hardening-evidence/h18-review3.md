# H18 review 3

2026-12-20, a fresh named `reviewer` of the review-2 delta (snapshot 3, `/tmp/h18/snap3` = `1f269814c5` + the review-2 fixes). Returned as its final message; saved verbatim below. Probes: `h18-review3-probes.tar.gz` (sha256 `fd48129a8e65dd64753d8f3ce60c1bd261504fb5a405e58af1a7477560ce58e9`, no binaries). The parent checked that hash and `out/harness.txt`. The substring wording, the `./lib.js` gap and the `// stderr:` table were applied with the acceptance. The stderr-ignored compatible comparison is recorded in PROGRESS.

---

READY

Review 2's fixes hold. Nothing in the delta silently accepts a crash, a hang, or an internal compiler error on a classified run, and the docs match the code closely enough that a later session would not be sent the wrong way.

## What I verified

From `/tmp/h18/snap3`, `go test -count=1` with overlays under `/tmp/h18/review3` (snap3 and snap2 were not written). `mut3`'s `corpus_test.go` and `run_test.go` still match snap3. The mutant script's old strings are the lines now in snap3, and `/tmp/h18/mut3-logs` show the unmutated probes failing and each removed rule letting its probe pass. I did not re-run the full suite.

Replay of review 2's harness and the faked-build probe (`out/harness.txt`, exit 1, every subtest failed for the new reason):

- `bug_unreachable` fails in `assertNoCrashOrHang` on `Uncaught Error: internal compiler error: a function ended without returning its value`.
- `hang_both` and `hang_both_output` fail because Node's exit code is less than 0 (about 30s each; pts is not run).
- `bug_hang` fails because pts's exit code is less than 0.
- `compat_threads` fails on `// threads: 1 2`. `unsupported_with_out` fails because a `.out` and `// exit: 7` pin a run.
- `*diagnostic.InternalError` and a PTS9001 diagnostic both fail in `assertCompileErrors`.

Still green: `TestCorpusMatchesNode` on `data/matrix_transpose_table`, `errors/exhaustive_switch_never` (by design) and `errors/builtin_error_sources` (unsupported). The log line was `3 programs: 0 Node-identical, 2 intentional differences, 1 unsupported, 0 failing`. `TestNodeCopyRenamesOnlyModuleSpecifiers`, `TestModulesThatDontParseAreErrors`, `TestParReadsAreViewsOnlyWhereTheyNameThePreludesPar`, and `TestParallelScriptFeaturesAreFoundInEverySyntacticPosition` passed.

Other probes (`out/pass1.txt`, `out/behave.txt`, `out/ice_same.txt`, `out/user_phrase_mutant.txt`):

- `process.exit(3)` with the same stdout passes `assertSameAsNode` (`progs/exit_match.pts`).
- A subclass field read during `super()` is exit -1 under pts and exit 1 under Node (`progs/sigsegv_candidate.pts`). The identity comparison fails on the exit codes. I did not get Node exit 0 with a pts signal from one source; `-1 != 0` is the same `assert.Equal` in `run_test.go`.
- `isPlainTypeScript(t, "const = ;\n")` fails the test with `main.pts:1: doesn't parse: Variable declaration expected.` The `!isPlainTypeScript` assertion never gets to succeed.
- `frontend.Load` on `const n: int = "no"` returns a non-nil program and one TS2322 diagnostic, and `programFeatures` still reports the prelude `int`. Empty source, a missing import, `declare global`, a generic, and `(1 as any).par` do not panic the walk. The ignored error is diagnostics; the checker still answers. That `_` is unchanged from snap2.
- `nodeModuleSource` still rewrites `./lib.pts`, `../lib.pts`, `pts:path`, `import type` from `pts:fs`, and `export *` from `./more.pts`, and still leaves the string `"pts:sync"` and `declare module "pts:path"` alone. The move did not change that.

## Findings

**In scope, not a reason to reject.** `assertNoCrashOrHang` (`pts/tests/corpus_test.go` lines 179–182) is a substring search, not the runtime sentence. `progs/user_phrase_bydesign.pts` is a real by-design difference (a caught out-of-range read: pts prints `caught`, Node prints `undefined`) whose only stderr is `console.error("internal compiler error")`. On snap3 the test fails. With that one line removed (`overlay-nosubstring.json`, `out/user_phrase_mutant.txt`) it passes as `by design`. The runtime's own text is `Uncaught Error: internal compiler error: a function ended without returning its value` (`pts/runtime/src/runtime.c`). The same words on stdout do not trip the check (`progs/stdout_phrase_bug.pts` passes as `bug`). No corpus program contains the phrase. This fails closed, and it is the check review 2 asked for. D-242, SPEC §9.155, and `pts/tests/README.md` say "the runtime's" message; the code is any stderr substring. Worth a wording tweak, not another round.

**In scope, not a hole.** `pinsRun` (`corpus_test.go` line 93) treats exit code 0 as "not a pin". `readSpec` stores `exitCode` as an `int` (`pts/tests/spec_test.go` lines 15 and 74–79), so a missing `// exit:` is already 0. `progs/exit0_unsupported.pts` is accepted and still has to fail with the named PTS1001. `progs/exit0_compatible.pts` is compared with Node. `// exit: 1` is rejected (`progs/exit1_compatible.pts`). A bare `// threads:` parses as no counts (`spec_test.go` lines 99–105) and is accepted (`progs/bare_threads.pts`); `// threads: 1 2` and `// publication: strict` are rejected. Neither blank line changes a run.

**Out of scope (pre-existing; the delta did not make it worse).** `assertSameAsNode` (`run_test.go` lines 127–133) never looks at stderr. `progs/ice_same_exit.pts` is an uncaught `pts_unreachable` (stderr is the runtime sentence, stdout empty, exit 1) followed by `process.exit(1)`. Node also exits 1 with empty stdout, so the identity comparison passes. D-242 limits the new stderr check to `by design` and `bug` runs, which matches the code: the same program under `bug` would fail `assertNoCrashOrHang`. A `try/catch` does not swallow it (`progs/ice_caught_same.pts`: pts exit 1, Node prints `done` and exits 0, and the comparison fails). This is the H29/H22 fall-off-the-end behavior meeting a comparison that has never included stderr. A later change could apply the same stderr check inside `assertSameAsNode`.

**Out of scope as a silent skip, in scope only as an incomplete list.** `./lib.js` is not loaded for name resolution (`TestR3SyntaxVersusNames/lib.js`: features empty). D-242's known gaps say so. SPEC §9.155 and `pts/tests/README.md` (the known-gaps sentence) and the H18 bullet in `PROGRESS.md` list destructuring, a parenthesized key, and `declare global`, but not `./lib.js`. An unimported helper's `parallel` keyword still counts; an unimported `.par` does not. That matches the comments added for R2-3. pts cannot resolve `./lib.js` either, so the gap fails rather than skips.

`pts/tests/README.md`'s directive table still says only `TestRun` checks `// stderr:`. A `by design` program goes through `assertRunAsExpected`, which does check those lines. The corpus section of the same file says they are pins. The table is the stale sentence.

## Archive

`/tmp/h18/review3/probes.tar.gz`
sha256 `fd48129a8e65dd64753d8f3ce60c1bd261504fb5a405e58af1a7477560ce58e9`
