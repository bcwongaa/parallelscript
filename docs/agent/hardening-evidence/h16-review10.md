# H16 review 10: ready, with a medium finding the parent counts as not ready

Review of `91ae9eb4b` (the review-9 follow-up) by a fresh `reviewer` subagent (claude-opus-5-5), 2026-12-09. Its report follows verbatim, apart from this header. Probe archive: `h16-review10-probes.tar.gz` (1,046 entries, `h16-review10/MANIFEST.txt`, `replay.sh`; checked for private keys and binaries: none). The parent's disposition follows the report.

The required four-job suite on `91ae9eb4b` (snapshot `/tmp/h16-snap5`) passed: exit 0, **6,998 pass / 415 skip / 0 fail**, ten packages PASS, corpus **264 / 36**, empty stderr, 58,427 snapshot files unchanged. This suite does not accept H16.

## Report

READY

`91ae9eb4b` fixes C388–C391. I found no memory-safety, GC or ordering problem in the new run-time read: the C stays safe under ASan, UBSan and TSan, and it reads members in Node's order. Two problems are left, neither of which blocks H16: a member the type leaves out can still come out silently wrong (F1), and `Response.json` got slower (F3). If you count F1's silent loss as C388's class, treat the verdict as NOT READY.

Tags: n10 = `91ae9eb4b` (`/tmp/h16-snap5`), n9 = `a302033b4`, n8 = `390086b52`, pre = before H16. Probes are under `/tmp/h16-review10/p/`. The archive is `/tmp/h16-review10/h16-review10-probes.tar.gz`: 1,012 files (1,046 entries), with `MANIFEST.txt` and `replay.sh`, and no private keys. The repo checkout is still clean.

## Findings

### F1 (Medium, silent wrong value; reachable since 91ae9eb4b): non-string values in a `headers` member the type leaves out are dropped
When the type doesn't declare `headers`, the value is read by name at `pts/lower/objects.go:1204`. It then goes through `lower.go:1074` and `dynamicHeadersInit` (`objects.go:1609`) into the run-time header walk. In `pts/runtime/src/map.c`, `header_set_value` (line 399) keeps only strings and undefined; number, boolean and object fields fall through to `default: break` (line 471). Every other wrong type on this path throws a TypeError; header values are the only ones lost silently.

`/tmp/h16-review10/p/a/a10-header-walk-values.pts`: `rw = { status: 201, headers: { "content-length": 0, "x-count": 3 } }` given to a type that only declares `status`.

| run | `values` line | `resp` line |
|---|---|---|
| Node | `values a=1 b=true c=null d=undefined e=s f=obj` | `resp 201 0 3` |
| n10 | `values a=null b=null c=null d=undefined e=s f=null` | `resp 201 null null` |
| n9 / n8 | every header lost | `resp 201 null null` |
| pre | PTS1001 at compile time ("…holds `headers` as another type") | same |

- `a07-header-walk.pts`: Node `mixed 1 2 3`, n10 `mixed 1 null 3`.
- `a05` shows the same with one number value.
- The new `fetch_init_undeclared_members.pts` never reads `headers` by name, because every narrow type in it declares `headers`. Neither this path nor the TypeError path in F2 has a test.
- Suggested fix: convert each value as Node does (string conversion, then the byte-string check), or throw a TypeError that names the header. Don't skip it.

### F2 (Low, new behaviour; pre refused at compile time, n9 and n8 dropped silently): members the type leaves out, holding the wrong type, throw a TypeError where Node converts
Probes: `a02-wrong-types.pts`, `a03-wrong-body.pts`.

| member value | Node | n10 |
|---|---|---|
| `method: 5` | `ok 5` | `TypeError Expected string \| undefined, got number` |
| `method: null` | `ok null` | TypeError |
| `status: "201"` | `201` | TypeError |
| `statusText: 7` | `"7"` | TypeError |
| `body: 42` | `"42"` | TypeError |
| `status: null` or `true` | RangeError | TypeError |

- A `Map` as `headers` (`a08`): Node reads its pairs (`x=1`), n10 throws a TypeError.
- The message doesn't name the member. Node's does, e.g. "RequestInit: Expected signal … to be an instance of AbortSignal".
- This matches D-070: the same objects through `any` throw in every version (`a04`). But pre's diagnostic shows the concrete holder type is known at compile time.
- Suggested fix: record the choice in `DECISIONS.md`, or refuse at compile time where the concrete types show a holder of another type. Either way, name the member in the error.

### F3 (Medium, performance; new in 91ae9eb4b): `Response.json` costs 1.77× the instructions
`http.pts:415` builds `filled = new Headers(headers)`. The constructor then copies it again at `http.pts:382`, through `init.forEach` (`http.pts:85`), which sorts and combines the headers.

`p/perf/perf01-json.pts` (20,000 calls, callgrind, `PTS_THREADS=1`):
- n9: 277,856,997 instructions; n10: 492,524,603 (about 10.7k more per call).
- Wall time: 0.08–0.11 s on n9, 0.18–0.19 s on n10.
- `Headers_private_sorted` alone accounts for 97M.
- The plain constructor costs the same: `perf03`, 209.2M vs 209.3M.
- What programs can see is unchanged. `get`, `forEach` and `getSetCookie` match (`j01`), and the server writes headers through `forEach` (`http.pts:614`), so the wire output is the same.
- Suggested fix: pass the body type through a module-private hook, as `addReceived` and `bodyOf` do, so the headers are built once.

### F4 (Low, new test): `errors/request_init_conditional_literal.pts` locks in a long message
For `flag ? plain : { method: "DELETE" }`, the message is "converting {body?: …; headers?: …; method?: …; redirect?: …; signal?: …} to {method: string; note: string} | {method: string}". It names RequestInit's whole copy shape, which the user never wrote, instead of a field. There is no `objectN`, so C391 is met. The conversion is H29's, but the test will need its message updated then.

### F5 (Low, performance): a class with no subclasses still pays the run-time reads
`p/e/e04-leaf-class.pts`: `class Opts { method; headers }` gets 3 `pts_dynamic_get` calls, for body, redirect and signal. Program objects can't be extended ("Cannot add property method, object is not extensible", `b05`), so these reads always return undefined. A class with no subclasses could skip them, as a literal's own shape does.

## Pre-existing, outside H16 (for the record)
- **UBSan:** the sanitize profile's `-fsanitize=function` aborts every dynamic class getter call at `pts/runtime/src/dynamic.c:242` (`pts_call_getter`). It happens on pre too, through `any` (`p/san/any-getter.pre.san.err`). n10 now sends fetch inits through it, so `fetch_init_undeclared_members` aborts under `PTS_BUILD_PROFILE=sanitize`. It isn't recorded anywhere in the docs. With `-fno-sanitize=function` (`cc-nofn.sh`), ASan and UBSan are clean on the new test, `a01` and `c01`, and TSan is clean on `c01`.
- **http library** (`a06`, `a12`, the same on pre):
  - `redirect: "bogus"` is accepted, where Node throws a TypeError;
  - `new Request(url, { body })` with GET is accepted, where Node throws a TypeError.
- **Spread** (`g12`, every version): `{...n}` of an interface-typed value drops members the type doesn't declare. So `new Request(url, {...narrow, body})` loses hidden members (`g07`: Node `PUT manual`, n10 `PUT follow`; pre refused).
- **JSON data** (`b06`, D-071): JSON.parse data converted to a narrow interface is copied down to its declared members, so `JSON.stringify(n)` differs from Node too. Since n8, `new Request(url, n)` silently gives GET where pre refused.

## What held (matches Node on n10)
- **Read order** (`a01`): body, headers, method, redirect, signal; and headers, status, statusText. This holds for declared and undeclared getters interleaved, across interface, class and subclass sources, for `new Request`, `new Response` and `Response.json`.
- **Getter reads** (`a09`): each getter is read once per copy, and a throwing getter stops the later reads. The relaxed-cast line in `a09` differs only by C384 timing.
- **Sources:**
  - generics: constrained T, generic classes, generic methods (`b02`);
  - optional unions (`b03`);
  - `typeof`, default, reassigned, push, field, Map and closure places (`b01`, `b04`);
  - `.par` and `parallel` (`c01`);
  - async, generators, async generators, closures, and init values from `await` or iteration (`c02`);
  - `fetch` against a local server (`f01`, checked against expected lines; Node can't run pts `serve`): PUT and POST bodies, a subclass getter body, and an aborted hidden signal.
- **Hidden values handled correctly:** private `#` and static members aren't read (`h01`). A Request or Response as init works (`e03`). Hidden `Headers` objects, pairs and getter records work (`a11`).
- **Null and undefined members:** undefined is treated as absent; null signal and null body match Node; null headers is a TypeError in both.
- **C389:** the change is equivalent to before. For any operand that isn't an iterator result, `interfaceCast` already returned a plain `ClassCast`. Iterator-result conditionals and `||` (`d01`) and relaxed user-interface casts in `?:`, `||` and `??` (`d02`) match in every version.
- **Response.json** (`j01`, and `j02b` = review 9's `j02` without the 4-argument call): matches Node apart from the already-listed library gaps, and n10's output equals n9's. The 4-argument constructor is TS2554 again.
- **No added cost where nothing is missing:**
  - `e02` (a literal, a RequestInit variable, a class declaring all five members, an interface declaring all five) has 0 `pts_dynamic_get`.
  - `perf02` with RequestInit: 24.79M instructions on n9 vs 24.82M on n10.
- **Generic methods named status, statusText or headers** compile and match (`w01`–`w05`).
- **Repo tests:** `request_init_*`, `response_init_*`, `fetch_init_*` and `iterator_result*` (19 tests) pass on n10.
- **Review 9's 41 probes**, replayed on n10: all 41 outputs are byte-identical to the parent's recorded n10 outputs. The ones that still differ from Node are review 9's listed "not findings" (C384 timing, H29 unions, http library).

## Parent disposition (2026-12-09)

F1 is a silent wrong value in H16's own scope, so the parent counts this round as NOT READY and fixes it before acceptance. F3 is a cost the delta added and is fixed with it. Parent probes: `h16-review10-parent-probes.tar.gz` (22 members, `parent10/README.txt`; no private key).

### F1: confirmed, fixed (C393)

The parent's RED is `run/fetch_init_undeclared_header_values.pts` on `91ae9eb4b`: all five lines are wrong. For example, `request a=- b=- c=- d="undefined" e="s" f=-` where Node prints `request a="1" b="true" c="null" d="undefined" e="s" f="obj"`, and `response 201 null null null` where Node prints `response 201 0 3 0.5`. A class instance's number field (`class 3 …`) and `new Headers(anyValue)` lost values the same way.

`pts_headers_from_object` (`pts/runtime/src/map.c`) now turns every own property into a header with JS ToString (`pts_value_to_string`): typed number, boolean and sized-integer fields (`pts_value_of_slot`), object fields, dynamic values and getter results. An object's `toString()` runs, as Node's ByteString conversion runs it. A present undefined is still `"undefined"`, an absent optional (or a NULL pointer slot) still nothing, and an Error's inherited `name` and `message` are still skipped. A setter-only accessor is now the header `"undefined"`, which is what Node reads from it. The Headers constructor then validates each value, as before.

With the fix the test prints Node's five lines. The walk now also gives an Error's `cause` and an AggregateError's `errors` as headers. Node includes those too, and also the Error's own `stack`, whose newlines make Node throw "invalid header value". That divergence predates this change: C401, H29, with C382 and C385.

### F2: confirmed; intentional (C394, D-239)

A member of another type that a narrow type hides throws D-070's TypeError. The same object given through `any` throws in every version, and D-239 keeps the two paths the same. Node converts such a member. `run/fetch_init_undeclared_member_types.pts` locks the TypeErrors (`method: 5`, `body: 42`, `status: "201"`) and a member of the right type. Naming the member in the run-time message is H22's ("name failing … fields"). REVIEW_LATER lists the choice.

### F3: confirmed, fixed (C395)

`Response.json` now builds its response with a null body. The constructor checks the status, then fills the headers once from `init.headers`. `json` then adds `content-type: application/json` if the headers have none, and stores the body. `#body` is no longer `readonly`; it is private, so programs can't see the change. `responseStatus` is inlined back into the constructor, which is its only caller.

Callgrind (`PTS_THREADS=1`, 20,000 calls of `perf01-json.pts`):

| version | perf01 (Response.json) | perf03 (constructor) |
|---|---|---|
| `91ae9eb4b` | 491,887,710 | 209,294,727 |
| fix | 277,796,847 | 209,218,740 |

The fix is back to `a302033b4`'s 277,856,997.

### F4: noted on C391 (H29)

The test's message names RequestInit's whole copy shape. H29's conversion of the conditional will replace it, and the test with it.

### F5: deferred (C396 → H27)

Skipping the run-time reads for a class with no subclasses needs whole-program subclass knowledge, which the lowering doesn't keep when it lowers a copy. Programs already behave correctly, so under the 2026-10-22 time-box rule this is `DEFERRED.md#h16`, owned by H27.

### The reviewer's pre-existing list

- **UBSan `-fsanitize=function`:** C397 → H20. No CI job runs TestRun under `sanitize`; the nightly uses `publication`.
- **http library validation:** C398 → H29.
- **Spread of an interface-typed value:** C399 → H29.
- **JSON data copied to a narrow interface:** C400, intentional under D-071, listed in REVIEW_LATER.

### Tests run on the follow-up

- `TestRun` for the 12 fetch, Request and Response tests (including the two new ones) passes.
- `TestHTTPServer`, `TestExampleAPIServer` and the 70 `TestRun/docs/` subtests pass.
- `TestRuntimeUnitTestsPassUnderSanitizers` passes for `map_test.c`, `dynamic_test.c`, `object_test.c` and `error_test.c`.
- `go test ./pts/lower/ ./pts/cgen/` passes.
