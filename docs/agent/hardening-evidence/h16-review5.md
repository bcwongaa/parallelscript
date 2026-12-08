# H16 review 5 — not ready

2026-12-08. Review of `f73de6be4` (own an assigned Error name and omitted message). Verdict: **NOT READY**. Five findings: four correctness, one performance. The follow-up in this commit is not acceptance. Do not tick H16.

**Provenance.** The session that ran this review was cut off after the reviewer returned and before the report was saved. Its probe archive `h16-review5-probes.tar.gz` (504 members, no private key) and an uncommitted follow-up were left in the tree. That session's transcript is not on this machine. The 2026-12-08 claude-opus-5-5 session reconstructed the findings below from the archive: its `MANIFEST.txt`, the probe sources, and their `.new` (snapshot `f73de6be4`, CLI `d322b3b4…`), `.base` (`70a60bca9` runtime with a `classes.go` overlay) and `.node` (Node 24) transcripts. The parent re-ran each finding on HEAD (`74155dbc7`, the same code as `f73de6be4`). The reviewer's own wording and any finding the archive does not show are lost. Parent probes are in `h16-review5-parent-probes.tar.gz`.

## Findings

### 1. A message passed to a constructor is dropped when it is another error's omitted message

`f73de6be4` marked an omitted message by pointer: the static empty string. `new Error(e.message)`, where `e` was `new Error()`, stored that same pointer, so the header walk skipped a message the program passed. Node keeps it as an own `""`.

| probe | `f73de6be4` | Node |
|---|---|---|
| `f1-ctor-sentinel`: `new Error((e as Error).message)` in a catch | `wrapped "" null` | `wrapped "" ""` |
| `holes`: `new Error(m)`, through a variable, `TypeError`, `super(m)`, `AggregateError`, with `cause` | message header `null` (6 lines) | `""` |
| `holes3c`: `String(m)`, `` `${m}` ``, `m.trim()` | `null` | `""` |

### 2. A program's own class named `DOMException` loses its name and message

The header walk skipped both slots when any class in the type chain was named `DOMException`. A program may declare its own.

`f2-user-domexception` / `userdom`: `class DOMException extends Error {}`, `e.name = "Mine"`. `f73de6be4` prints `user-dom null null`; Node prints `"Mine" "boom"`.

### 3. A subclass of the library's `DOMException` loses its own field

`domfield`: `class S extends DOMException { name = "Mine" }` and `{ message = "own" }`. `f73de6be4` prints `null null` for both. Node prints `"Mine" null` and `null "own"`: the subclass's field is an own property, and the other slot stays the prototype getter's.

### 4. Every string field store pays an out-of-line call

`fieldStore` wrapped every `string` field store in `pts_error_own_string`, a call that compares the value with nine immortal strings. `pts_optional_set` called `pts_error_own_stored_string` on every optional store, of any type. `perf.emit.diff` shows `c->a = pts_error_own_string(…)` for a class with no `name`.

| probe (callgrind instructions) | before the Error name work (`ab9ee1ec1`) | `f73de6be4` |
|---|---|---|
| `perfsmall`: two string field stores per iteration, 2M iterations | 110,887,572 | 304,893,891 (2.75×) |
| `perfopt`: a number and a string through `{ v?: number }` / `{ s?: string }` | 724,855,283 | 1,076,856,079 (1.49×) |

Wall time for `perf.pts` (200M iterations) in the archive was 0.82–0.97 s on the base and 3.14–3.35 s on the snapshot.

### 5. A getter in a spread RequestInit's headers literal names an `objectN`

`diag-objectn`: `new Request(url, { ...plain, headers: { get z() { return "1"; } } })` is `PTS1001: using a \`object6\` as a \`Headers\` is not supported yet`. Without the spread (`diag-nospread`), the same literal is `methods and accessors in hash-map objects are not supported yet` at the getter. This is not a regression of `f73de6be4`; the base gives the same message. H16's scope includes RequestInit diagnostics without internal `objectN` names, so it is fixed here. The parent found the same message for a ResponseInit with a spread, and for a headers literal with one plain field and one getter.

## Pre-existing, not H16

These print the same on `ab9ee1ec1`, before the Error name work, and on the follow-up. They are about an Error's own properties as reflection sees them, not RequestInit headers.

- **C382** (H29): `JSON.stringify`, `Object.keys`, `Object.hasOwn` and object spread see an Error's properties differently from Node. After `n.name = "Error"`, PTS `Object.hasOwn(n, "name")` is false, `JSON.stringify(n)` is `{}` and `Object.keys(n)` is empty; Node gives `true`, `{"name":"Error"}` and `name`. After `e.message = ""`, `Object.hasOwn(e, "message")` is false in PTS and true in Node. `{ ...err }` lists `name` and `message` in PTS. Node lists neither: `message` is own but not enumerable, and `name` is the prototype's until assigned. Probes `ordinary`, `rec-hasown` and `spread`.
- **C383** (H29): assigning `name` or `message` on a `DOMException` succeeds in PTS (`ok X`). Node throws TypeError (`threw TypeError Error`) because both are getter-only accessors on the prototype. Probe `rec-domset`. Review 4 noted the same.

Unsupported with a clean diagnostic, not findings: `Object.defineProperty` (PTS1001), `Reflect.set` (PTS1002), `structuredClone` (TS2304: no declaration), `for (e.name of …)` (PTS1001: `for...of` without a declaration of its variable), and calling `Error` without `new` (PTS1001).

## Follow-up in this commit (not acceptance)

An inherited name or message is now a flag on the string, not a pointer identity. `PTS_STRING_INHERITED` marks the eight born-with names and the omitted message, all static. The library's `DOMException` constructor ends with `pts_error_inherit_name_and_message(this)`, which replaces both slots with marked copies. A user class named `DOMException` is not marked, and a subclass's field initialiser runs after the constructor and stores an own string. The header walk skips a name or message slot of an Error only when its string carries the flag.

Each store that can reach an Error's name or message copies a marked string without the flag: `pts_error_own_string` (inline) on direct `string` stores to fields named `name` or `message`, `pts_error_own_value` on optional stores of those names, `pts_storable`'s string arm (dynamic, bracket and `Object.assign` writes), and `pts_error_init` for a passed message. Concatenation and slicing already drop the flag. Any other field store is the plain store it was before the Error name work, and an optional store no longer calls anything. `inherited()` sets the flag before it publishes the copy, as `string_internal.h` requires. The old order, flag after `pts_publish`, also passes the strict publication check, because the barrier after construction covers it, so this ordering is not a demonstrated bug.

A HeadersInit conversion of a literal's own object with a method or accessor reports `methods and accessors in hash-map objects are not supported yet` at that member, the message the literal gets without a spread. That conversion always failed before. A variable holding an object with getters is unchanged and still copies them (`impure-h`).

## Evidence

- RED on HEAD `74155dbc7`: `request_init_shape.pts`'s new lines print `err-ctor-msg/super/agg/string/template null null`, `err-dom-name-field null null` and `err-dom-msg-field null null`. `request_init_user_domexception.pts` prints `user-dom null null` and `user-dom-unnamed null null`. `errors/request_init_spread_accessor_headers.pts` reports `using a \`object6\` as a \`Headers\`` (lines 12 and 14) and `\`object7\`` (line 13).
- GREEN: all 45 expect lines of `request_init_shape.pts` and both of `request_init_user_domexception.pts` match, and Node 24 prints the same 47 lines. The errors test reports the hash-map message at each getter (11:47, 12:41, 13:49, 14:52).
- More ways an inherited string reaches a store (`holes4.pts`): a generic setter, an assignment in a loop body, computed literal and `any` keys, `String`, a template, `trim`, `slice`, concatenation, `Object.assign` from another error, a DOMException's text passed on or assigned, a map value, an array element, a field initialiser and a plain optional field. All match Node.
- Performance (callgrind): `perfsmall` 110,892,317 and `perfopt` 728,860,326 instructions, against 110,887,572 and 724,855,283 before the Error name work. The emitted C of both probes is byte-identical to `ab9ee1ec1`'s.
- emit-c sweep of 1,471 test programs, `ab9ee1ec1` against the follow-up: 1,265 identical. In the other 206, every differing line is a store to a field named `name` or `message` wrapped in `pts_error_own_string` or `pts_error_own_value`, the DOMException constructor's new call, or a `#line` of `pts:internal/abort` shifted by that call.
- `constructions_runtime.pts` (strict publication check) now also makes a `DOMException`: passes.
- Focused: all of `TestErrors`, `TestRun/request_init*`, header, accessor, record, spread, object-literal, error, DOM and abort run tests, and `TestConstructionsReachOtherThreadsWhole` passed. So did `go test ./pts/lower/ ./pts/cgen/`, and the runtime unit tests with the sanitizer builds of `error_test.c`, `object_test.c`, `dynamic_test.c`, `map_test.c` and `string_test.c`.

This is not the four-job suite. **CI: pending**, not polled. This does not accept H14, H14c, H14c2 or H09. Do not pop the H14 stashes. Do not tick H09b5c.
