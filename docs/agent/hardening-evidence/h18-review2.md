# H18 review 2

2026-12-14, a fresh named `reviewer` (claude-opus-5-5) of snapshot 2 (`/tmp/h18/snap2` = `1f269814c5` + the checker-resolved check). Returned as its final message; saved verbatim below. Probes: `h18-review2-probes.tar.gz` (no binaries). The parent's dispositions are in `h18.md`, "Review 2's findings".

---

**H18 review 2 (snapshot `/tmp/h18/snap2`, base `1f269814c5`): NOT READY as frozen.** One small in-scope fix (R2-1) and the doc rewrite (R2-7) are needed. Everything else in the slice held up under probing, and the four-job suite is green.

## What I verified
- **Snapshot:** it matches `snap2.sha256`. Your 11:31 submodule fix came before any of my build probes, so none needed re-running.
- **suite2:** exit 0, empty stderr, **7,187 pass / 381 skip / 0 fail**. `TestCorpusMatchesNode` passed all 300 subtests. Its logs say:
  - `corpus, as run: 300 programs: 270 Node-identical, 8 intentional differences, 22 unsupported, 0 failing; 0 failed their checks, 0 skipped`
  - the inventory line gives the same 270 / 8 / 22 / 0, so the claimed counts are confirmed from the runs.
- **Against suite1 (binder detector):** the same 381 skips. The +44 passes are the new detector subtests; the 4 old `TestParReadsBeside…` subtests were renamed. No test moved to skipped.
- **Cost:** `pts/tests` took 1,010 s against 1,001 s, which is noise. The check over all 1,494 programs takes 21.1 s sequentially at GOMAXPROCS=2. Only 105 programs are loaded, at 60–130 ms each.
- **Detector audit:** 135 programs come out ParallelScript, 1,352 plain, and none fails to parse. I read the 65 programs whose only features are number types or `.par`; all are genuine integer or `.par` programs. I found no false ParallelScript anywhere.
- **Races:** 48 programs run through `programFeatures` from 4 goroutines under `-race`, plus the new detector tests: clean.
- **By-design pins:** all 8 were built and run 5 times each. Stdout, exit code and the pinned stderr prefix were identical every time.
- **Unsupported programs:** each was lowered with every specialization (AllInstances, ValueInstances, DeclaredInstances). Every one gives only PTS1001 and none gives an internal error. All 8 by-design programs lower cleanly.
- **Detector probes:** 59 cases; the 4 that differ from my expectation are listed in R2-5. The other notable results:
  - correct for re-export chains, `export *`, `import type`, hoisting, namespaces, helpers under `<name>/`, `globalThis`, unicode-escaped names, unions, typed arrays, `this.par`, decorators, `using`, labels, JSDoc, type errors and missing modules.
  - `declare global` programs that augment with `var parallel` or an Array `par` count as ParallelScript. pts rejects them anyway (TS2300 "Duplicate identifier"), so this is harmless.
- **Node copy (`nodeModuleSource`):** I ran 23 shapes. All are correct: `import = require`, `import type =`, `export *` (also `as`), side-effect imports, template-literal and `with {…}` specifiers, string export names, `\u{61}` escapes, line continuations, `typeof import`, comments and templates left alone, mixed lines. The one exception is in out-of-scope point 3.

## Findings

**R2-1 (in scope, must fix; latent): the `bug` category hides compiler crashes and run-time "internal compiler error"s.** This breaks the plan's "never silently skip crashes" and the comment "A crash or a hang is never classified away" (`corpus_test.go:146`, also D-242).
- On any build error, `assertKnownBug` (`corpus_test.go:147-159`) only calls `t.Logf` and returns. That includes `*diagnostic.InternalError`, i.e. PTS9001 and C the C compiler rejects.
- At run time, `pts_panic` exits with code 1, so a run that reports an internal error still counts as "differs from Node".
- **Repro:** `/tmp/h18/review2/progs/bug_unreachable.pts`, an exhaustive `switch` fed `JSON.parse('"c"')`. pts prints `Uncaught Error: internal compiler error: a function ended without returning its value` and exits 1. Node prints `undefined`. `TestR2HarnessProbe/bug_unreachable` passes as category `"bug"` (`harness1.txt`).
- `unsupported` already rejects PTS9001, so the two categories are inconsistent.
- **Fix:** in `assertKnownBug`, fail on `*diagnostic.InternalError` and other build errors that aren't compile diagnostics, and on stderr containing `internal compiler error`. Alternatively, narrow the claim in the comment and in D-242.
- There are 0 `bug` programs today, so the code is latent; the overstated claim is not.

**R2-2 (should fix; behaviour unchanged from HEAD): a compared run where pts and Node both hang counts as Node-identical.**
- `assertSameAsNode` (`run_test.go:124-130`) accepts two runs killed by the 30 s timeout: exit codes −1 and −1, same stdout. pts flushes line by line, so partial output matches too.
- **Repro:** `progs/hang_both.pts` (`setInterval(() => {}, 1000)`) and `hang_both_output.pts` (prints a line first) both PASS after 60 s.
- **Fix:** add `assertExited(t, want)`, so Node must exit by itself. No program in run/, docs/examples or the corpus ends by a signal; I grepped for `process.kill`, `abort` and `SIGTERM`/`SIGKILL`.
- It belongs to H18's honest-count goal; failing that, H19.

**R2-3 (should fix; latent): unimported modules are half-checked.**
- The comment on `libraryNames` (`features_test.go:137-139`) says a module the entry doesn't import isn't checked. But the syntax walk still reports the `parallel` keyword and `pts:` modules found there.
- **Repro:** probe D15, where `extra.pts` holds `parallel for` and is never imported, comes out ParallelScript. D15b, the same with only `.par`, comes out plain.
- No helper in the tree is unimported (checked). Either restrict the syntax walk to the modules the program loads, or fix the comment.

**R2-4 (test quality, low; latent): `isPlainTypeScript` (`features_test.go:29-32`) turns a parse error into "not plain".**
- So every `!isPlainTypeScript(...)` assertion in `TestPtsFeatures…`, `TestParallelScriptFeatures…`, `TestPreludeNames…` and `TestLibraryNames…` would pass for a source that doesn't parse.
- With an overlay that panics on the error, all current sources still parse, so nothing passes vacuously today.
- **Fix:** take `t` and `assert.NilError`.

**R2-5 (detector gaps, low; they fail loudly, never skip):**
- `.par` read through destructuring is missed and taken as plain: `const { par } = xs` (D1), `function f({ par }: number[])` (D3), `({ par } = xs)` (D3b). So is `xs[("par")]` (D33).
- pts rejects destructuring with `PTS1001: destructuring the property par of a number[]` (`progs2/d1.pts`), so no such program can be silently skipped.
- A helper imported as `./lib.js` isn't loaded (D16c). pts can't resolve it either, so it can't silently skip.
- The comment on `TestParallelScriptFeaturesAreFoundInEverySyntacticPosition` says "`.par` however it is read". Soften it, or handle the case with `GetPropertyOfType(GetTypeAtLocation(pattern), "par")`.

**R2-6 (nits):**
- `declaredInLibrary(checker *checker.Checker…)` and `checker, release :=` shadow the imported `checker` package.
- `corpusReport.skipped` and the initial `"unchecked"` category can never be counted; they're dead.
- `nodeModuleSource` now lives in `features_test.go`, away from `runNode` and `nodeModulePath`.
- The test name `TestParReadsAreViewsWhereTheyReadTheLibrarys` reads as a typo.
- The edit at `spec_parse_test.go:63` (declaring `xs`) is legitimate. With `xs` undeclared, the checker no longer types the read as the prelude's `par`. The commit message must say so.
- Hygiene checks that don't exist yet (`compat_threads` and `unsupported_with_out` pass):
  - a compatible program's `// threads:` line isn't rejected;
  - an `unsupported` program's stale `.out` or `// exit:` isn't rejected.

**R2-7 (docs, must fix):** README.md, SPEC §9.155 and its title, ARCHITECTURE, `pts/tests/README.md`, D-242 and `h18.md` must say:
- **What syntax settles:** each module is parsed, and a parse error fails the test (it no longer "counts as ParallelScript"). Syntax settles the keyword (`NodeFlagsPtsParallel`) and `pts:` modules other than Node's five, in imports, exports, `import =`, import types, dynamic imports and module declarations.
- **What the checker settles:**
  - Candidates are any identifier `parallel`, `par` or a `numeric.Names` name, and a string-literal `["par"]` key.
  - If any candidate is present, the program is loaded with `frontend.Load` over a vfs rooted at `/program/`.
  - A candidate is a feature exactly when its symbol has a declaration in `ptslib:///prelude.d.ts`. For `{ parallel }` that is the shorthand's value symbol.
  - So exported, namespace, enum and string or computed-key declarations, and reads through `any` or a `Record`, are plain. `globalThis.parallel`, `typeof parallel`, heritage clauses, `export default parallel` and `export = parallel` are features.
  - `declare global` augmentations count as features.
- **Known gaps:** the R2-5 cases (they fail rather than skip), and R2-3 unless fixed.
- **Cost:** 105 of 1,494 programs are loaded, 60–130 ms each; the full suite time is unchanged.
- **Risk:** the checker under test now decides what gets compared. In the corpus a detected feature fails the test, so a wrong detection can't skip a program silently. In run tests the skip message lists the features, and TestRun still checks their expected output.
- **D-242 "Alternatives rejected":** the checker approach is now the chosen one. List the binder-scope detector as rejected (review 1 found 28 wrong cases), and drop the "`.par` rule is the one heuristic … no program has such a member" paragraphs.
- **D-242 "`by design`" text:** "a signal or the harness timeout fails", for `bug` as well as `by design`.
- **`pts/tests/corpus/REPORT.md`** is stale: it still says 269/23 and "H18 will…". The README now links it as "the corpus report", so it needs an H18 entry with the as-run line.

## Out of scope
1. **Fallback can hide an internal error.** `compileC` falls back to the next specialization on an internal error too, so an internal error in an early specialization is hidden when a later one reports PTS1001. The `unsupported` check sees only the final error. All 30 classified programs are clean in every specialization (`fallback.txt`). This is the compiler's fallback policy (D-179) → H19/H22.
2. **Misleading run-time message.** A non-void function that falls off the end with a value outside its declared type reports "internal compiler error" at run time (D-020's `pts_unreachable`), where Node returns `undefined`. The message is misleading → H22, and the behaviour possibly H29.
3. **Node-copy edge cases.** A specifier with an escaped same-kind quote (`"./say \"hi\".pts"`) is rewritten into broken JS. A `.json` specifier becomes `.json.mts`, which is `nodeModulePath` behaviour unchanged from HEAD. Negligible.

## Verdict
**NOT READY** as frozen. Small delta to READY:
- fix R2-1, either in code or by narrowing the claim;
- land R2-7;
- recommended in the same pass: R2-2 (one line), R2-3 and R2-4.

If code changes, re-run focused tests (`TestCorpusMatchesNode`, the detector tests, the review probes) and then the four-job suite.

## Files
Probes are archived in `/tmp/h18/review2/probes.tar.gz` (sha256 `174272d8…93c0`; no binaries). It contains:
- probe tests and overlays: `zz_r2_{detector,harness,audit,race,fallback}_test.go`, `features_strict_test.go`, `overlay-*.json`
- programs: `progs/`, `progs2/`
- outputs: `det1.txt`, `harness1.txt`, `audit.txt`, `race.txt`, `fallback.txt`, `bydesign/`

To reproduce, run from `/tmp/h18/snap2`, for example:
```
go test -count=1 -v -overlay /tmp/h18/review2/overlay-harness.json -p 1 -parallel 1 -run '^TestR2HarnessProbe$' ./pts/tests/
```

None of my probe processes are still running. `/tmp/pts-tests-1814907063` (11:25) is not mine.
