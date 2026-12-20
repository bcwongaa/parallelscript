# Corpus classification and executed results

Since H18 (2026-12-14, D-242), `TestCorpusMatchesNode` (`pts/tests/corpus_test.go`) runs every corpus program against its classification and logs the counts the runs showed; nothing in the corpus is skipped. The sections after this one are the history: H01a's baseline (2026-10-15), which separated labels from execution, and the changes since.

## Executed (H18)

The accepting four-job suite (2026-12-20, `GOMAXPROCS=4 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 4 -parallel 4 -timeout 40m ./pts/... ./cmd/pts/`, 7,187 pass / 381 skip / 0 fail) logs:

```
corpus, as run: 300 programs: 270 Node-identical, 8 intentional differences, 22 unsupported, 0 failing; 0 failed their checks, 0 skipped
```

- **Node-identical (270):** each printed what Node prints and exited as Node does, with Node's run ending by itself. This includes the five programs the old regex feature detection skipped (V02: `functional/debounce_throttle_clock`, `algorithms/lcs_diff`, `text/word_search_puzzle`, `text/spell_suggest`, `oop/memento_game_save`) and `oop/private_fields_wallet`, which was labelled `unsupported` but has compiled and matched Node since H10b.
- **Intentional differences (8):** each printed the output its `.out` file, `// exit:` and `// stderr:` lines pin, without a signal, a hang or an internal error, and Node printed something else or exited otherwise.
- **Unsupported (22):** each failed to compile with PTS1001 errors containing its `// error:` lines, and with no internal compiler error.
- **Known bugs (0).** A `bug` program must still fail to compile, without an internal compiler error, or still differ from Node, without a crash or a hang.

Every corpus program must be plain TypeScript (the parser- and checker-based check in `features_test.go`), so a false feature detection fails rather than skips. `pts/tests/corpus/report.sh` and `TestCorpusSkipsAreClassified` list the inventory the skip lines claim (the same 270 / 8 / 22 / 0). Evidence: [H18](../../../docs/agent/hardening-evidence/h18.md).

## History: H01a (2026-10-15)

H01a, 2026-10-15; fresh compiler/runtime snapshot `1b13cfd954c0f6e62a250ffaab8f79ce0aa7b377`. The inherited 2026-10-14 baseline at `a35aff6f8` is retained separately with its original provenance. This report separates inventory labels from actual execution. It does not remove skip directives or repair feature detection; that is H18. H01b's independent defect-reproduction scope remains blocked and unchecked; corpus success does not complete H01.

## History: inventory (300 programs) before H18

`pts/tests/corpus/report.sh` derives these numbers from `// skip:` directives, not from running the programs (current as of H10a, 2026-10-24; H01a's were 267 / 8 / 24 / 1):

| Classification | Count |
|---|---:|
| Classified compatible | 269 |
| Intentional differences (`by design`) | 8 |
| Unsupported | 23 |
| Known bug | 0 |

The script's historical label `Node-identical` means **classified compatible**, not that it just executed that many Node comparisons. Its stronger execution-derived reporting is an H18 acceptance item.

## History: H01a's fresh execution

`PATH="$HOME/.local/node/bin:$PATH" GOMAXPROCS=2 PTS_REQUIRE_NODE=1 go test -count=1 -json -p 2 -parallel 2 -timeout 40m ./pts/... ./cmd/pts/` passed (exit 0). Within `TestCorpusMatchesNode`, there were **262 passing comparisons, 38 skips, 0 failures**, excluding the parent test event from the comparison count. Of those skips, 33 carry classification directives; five are additional false positives in the raw-text PTS-feature detector.

The parent independently built and ran each false positive and compared stdout and exit code with Node 24.21.0 (`--no-warnings --experimental-transform-types`):

| Program | PTS exit | Node exit | Exact stdout match |
|---|---:|---:|---|
| `functional/debounce_throttle_clock.pts` | 0 | 0 | yes |
| `algorithms/lcs_diff.pts` | 0 | 0 | yes |
| `text/word_search_puzzle.pts` | 0 | 0 | yes |
| `text/spell_suggest.pts` | 0 | 0 | yes |
| `oop/memento_game_save.pts` | 0 | 0 | yes |

Thus H01a independently verified **267 compatible programs** (262 in the suite plus five manual comparisons), while the default suite still enforces only 262. The 33 classified divergences were not all re-executed in H01a; their labels are not fresh confirmation of their current diagnostics/results. H18 must execute their documented outcomes and fail on crashes.

Current commands and retained outputs: [H01 evidence](../../../docs/agent/hardening-evidence/h01.md), [baseline counts and per-path outcomes](../../../docs/agent/hardening-evidence/h01a-baseline.json), [raw baseline events](../../../docs/agent/hardening-evidence/h01a-baseline.jsonl.gz), and [additional comparisons](../../../docs/agent/hardening-evidence/h01a-additional-comparisons.json). Historical records remain in `h01-baseline.json` and `h01-additional-comparisons.json`, not relabeled as this run. Final all-probe/classification acceptance remains H18/H34; no skipped or blocked scope is declared finished here.

## Changes since H01a

- **H09b4b2** (2026-10-21, D-197): `functional/reactive_signals.pts` prints what Node prints and is unskipped (it was `unsupported: PTS1001: values of type Function`: in `signal<T>`'s instances, `typeof v === "function"` narrows a `T | ((prev: T) => T)` to a union with a member no value has, such as `number[] & Function`, which now needs no IR type). Inventory: 268 classified compatible, 8 intentional, 23 unsupported, 1 known bug; `TestCorpusMatchesNode` runs 263 comparisons and skips 37.
- **H09b5c2b2b1** (2026-10-22, D-206): the fresh required four-job full suite executes **263 passing corpus comparisons / 37 skips / 0 failures**, unchanged classifications. Whole-suite test events: **2,441 pass / 341 skip / 0 fail**; build/suite exit 0, empty stderr, source/CLI hashes unchanged. Raw stream and exact commands are retained in [b1 evidence](../../../docs/agent/hardening-evidence/h09b5c2b2b1.md). Receiver-source pruning does not turn skipped classifications into passing comparisons or complete H18.
- **H09b5c2b2b2b2b2b1** (2026-10-22, D-212): the fresh frozen required four-job full suite executes **263 passing corpus comparisons / 37 skips / 0 failures**, unchanged inventory (268 classified compatible, 8 intentional differences, 23 unsupported, 1 known bug). Whole-suite test events: **4,442 pass / 341 skip / 0 fail**, all ten tested packages PASS, build/suite exit0, empty stderr; all6,713 selected source hashes, rebuilt CLI and eight reviewed hashes unchanged during the run. The new22-line fresh-inline-container fixture is outside the corpus and does not change classifications/skips. Exact commands, original failures, final raw stream and scoped review: [D-212 evidence](../../../docs/agent/hardening-evidence/h09b5c2b2b2b2b2b1.md). No H18 or broader-flow acceptance is inferred.
- **H09b5c2b2b2b2b2b2a** (2026-10-22, D-213): fresh frozen required four-job build/full suite executes **263 passing corpus comparisons /37 skips /0 failures**, unchanged inventory (268 classified compatible, eight intentional differences,23 unsupported,one known bug). Whole-suite events **4,641 pass /341 skip /0 fail**, all ten tested packages PASS, build/suite exit0, empty stderr; all10,482 selected source hashes, rebuilt CLI and ten reviewed hashes unchanged. The25-line object-pattern-container run/Node fixture is outside the corpus and does not reclassify any skip. Parent independently verifies20 supported reviewer-input strict-Node executions, four intentional PTS-only checked-write timing controls and eight unchanged unsupported outcomes through both exact APIs; unsupported outcomes are not passing comparisons. [D-213 evidence](../../../docs/agent/hardening-evidence/h09b5c2b2b2b2b2b2a.md) retains raw events/provenance. No H18, parent-flow or blocked-review completion is inferred.
- **H09b5c2b2b2b2b2b2b1** (2026-10-22, D-214): fresh frozen required four-job build/full suite executes **263 passing corpus comparisons /37 skips /0 failures**, unchanged inventory (268 classified compatible, eight intentional differences,23 unsupported,one known bug). Whole-suite events **4,888 pass /341 skip /0 fail**, all ten tested packages PASS, build/suite exit0, empty stderr; all8,148 monitored file hashes, rebuilt CLI and nine reviewed hashes unchanged during execution. This report update occurs only after the suite exits. The new21-line array-pattern-container run/Node fixture is outside the corpus and changes no classifications/skips. Parent independently replays eight reviewer-input exact-C native/strict-Node configurations and required/excluded target matrices; four unchanged unsupported contract conversions are AllInstances-only PTS1001 controls, not native comparisons or default-API claims. [D-214 evidence](../../../docs/agent/hardening-evidence/h09b5c2b2b2b2b2b2b1.md) retains original failures, exact final events and safe archives. No H18, broader-flow or provider-refused acceptance is inferred.
- **H09b5c2b2b2b2b2b2b2a** (2026-10-22, D-215): fresh frozen required four-job build/full suite executes **263 passing corpus comparisons /37 skips /0 failures**, unchanged inventory (268 classified compatible, eight intentional differences,23 unsupported,one known bug). Whole-suite events **5,217 pass /341 skip /0 fail**, all ten tested packages PASS, build/suite exit0, empty stderr; all **8,151 monitored file hashes**, rebuilt CLI and seven reviewed hashes unchanged during execution. This reporting entry is added only after the suite exits. The new18-line elided-container run/Node fixture is outside the corpus and changes no classifications/skips. Parent independently replays134 reviewer-source/target events and eight reviewer-input exact-C native/strict-Node configurations on both compilers/APIs; unchanged unknown/any contract conversions are explicit AllInstances-only PTS1001 controls, not native successes or default-API claims. [D-215 evidence](../../../docs/agent/hardening-evidence/h09b5c2b2b2b2b2b2b2a.md) retains original failures, exact raw streams, frozen manifests and independent scoped review. No H18, parent-flow or blocked-review acceptance is inferred.
- **H10a** (2026-10-24, D-218): `algorithms/lru_cache_map.pts`, the inventory's last known bug (`m instanceof MapLRU` narrowed a `Cache<string, number>` to tsc's `MapLRU<any, any>`, which the object isn't), prints what Node prints and is unskipped. The four-job full suite at `f54f8b5c1` executes **264 passing corpus comparisons / 36 skips / 0 failures**; inventory 269 classified compatible, 8 intentional differences, 23 unsupported, 0 known bugs.
- **H13a** (2026-10-26, D-229; implementation `c5647960a`, pushed): fresh build and the required frozen four-job full suite execute **264 passing corpus comparisons /36 skips /0 failures**, excluding the parent event. Inventory remains **269 classified compatible /8 intentional differences /23 unsupported /0 known bugs**; no corpus source or skip is changed. Whole-suite test events: **6,531 pass /406 skip /0 fail**, all ten tested packages PASS, build/suite exit 0 and empty stderr; all **7,123 monitored hashes**, including rebuilt CLI and reviewed public-policy docs, unchanged. The 178 new HTTP/verified-HTTPS framing leaves (181 events including parents) are outside the corpus. Exact commands, original RED/helper-fault correction, scoped reviewer READY and raw final stream/manifests: [H13a evidence](../../../docs/agent/hardening-evidence/h13a.md), [final summary](../../../docs/agent/hardening-evidence/h13a-final-summary.json). These are executed local results, not 269 executed comparisons, H18 completion, H13b acceptance or a new CI receipt. **CI: pending**; no query after startup.
- **H18** (2026-12-14, D-242): every program runs against its classification (above). `oop/private_fields_wallet.pts` is unskipped; inventory 270 classified compatible, 8 intentional differences, 22 unsupported, 0 known bugs, and the runs show the same.
