# H16 review 7 — not ready

Review of `745b645b2` (the review-6 follow-up) by the same `reviewer` subagent (claude-opus-5-5), resumed, 2026-12-08. Its report follows verbatim, apart from this header and the trailing session line. Probe archive: `h16-review7-probes.tar.gz` (2,400 members, `r7/MANIFEST.txt`, `replay7.sh`; no private key).

The required four-job suite on `745b645b2` (snapshot `/tmp/h16-snap2`) was **6,994 pass / 412 skip / 0 fail**, ten packages PASS, corpus **264 / 36** (inventory 269 / 8 / 23 / 0), empty stderr, 58,414 tracked-file hashes unchanged. The two skips that `8b025195d` lacked are the Node diffs of the two new `pts:http` tests, which the parent compared with Node by hand. This suite does not accept H16.

## Report

NOT READY

The round-6 crash fix works for index reads and for elements inside RequestInit/ResponseInit literals, and `mayBeError`, the copy skip and the ResponseInit read order all hold. Two things block:
- **A regression in 745b645b2:** ResponseInit is now copied wherever a value becomes a ResponseInit, not only when a Response reads it. That breaks aliasing and identity, and makes a frozen object writable, in programs that ran correctly on 8b025195d.
- **Round-6 finding 1 is only partly fixed:** `new Headers(x.at(0))`, `find`, `pop` and `any` still take the old checked conversion, which silently drops getters and rejects Errors.

Archive: /tmp/h16-review6/r7/h16-review7-probes.tar.gz (2,400 members, MANIFEST.txt, replay7.sh, run7.sh, no `PRIVATE KEY`). Paths below are relative to `r7/` in it.

## Findings

### 1. A ResponseInit is now a copy wherever a value becomes one (medium; regression of 745b645b2)
`adaptFetchInit` runs in `objectCast`, so assigning to a ResponseInit variable, passing a ResponseInit argument, or storing into a `ResponseInit[]` makes a new object. On 8b025195d these were plain interface casts, matching Node.

| probe (`copy/`) | n7 (745b645b2) | r6, base | pre | Node 24 |
|---|---|---|---|---|
| `a04`: `function f(init: ResponseInit) { init.statusText = "changed" }` called with a variable, then read back | `a04 orig orig` | `a04 changed changed` | — | `a04 changed changed` |
| `a07`: `const ri: ResponseInit = Object.freeze({…}); Object.isFrozen(ri)` | `208 frozen false` | `208 frozen true` | — | `208 frozen true` |
| `b03`: `(ri as any).status = 500` on that frozen ResponseInit | `b03 wrote 500` | `b03 threw TypeError` | `b03 threw TypeError` | `b03 threw TypeError` |
| `a11`: `seen.add(v); const ri: ResponseInit = v; seen.has(ri)` | `a11 false 211` | `a11 true 211` | — | `a11 true 211` |
| `b05`: class instance, then `o.status = 202`; `ri instanceof Opts` | `b05 201 false` | `b05 202 true` | `b05 202 true` | `b05 202 true` |

(— means pre was not run for that probe.)

- **Forms that compile for the first time in n7, with the same divergence:**
  - `b04`: `ResponseInit[]` holding a variable that is mutated later. n7 `b04 201 201`, Node `b04 299 299`.
  - `c01` res-getter-timing: one getter literal held as ResponseInit, used for two Responses. n7 `201 201 1 {"status":201}`, Node `201 202 2 {"status":203}`.
- **RequestInit has behaved this way since H16 (pre-existing):**
  - `b02` (identity): pre `true` like Node; base, r6 and n7 `false`.
  - `a05` (callee mutation): n7, r6 and base `GET GET`; Node `DELETE DELETE`; pre PTS1001.
  - `c02` (getter timing): n7, r6 and base `M1 M1 1 {"method":"M1"}`; Node `M1 M2 2 {"method":"M3"}`; pre PTS1001.
  - `b01` (frozen) and `a08` (a headers object changed after the literal is built) diverge the same way.
- **Suggested fix:** copy where the Request/Response constructor reads the dictionary, not at every conversion to the dictionary type.

### 2. Header objects from `at`/`find`/`pop` passed to `new Headers(...)`, or from `any`: getters dropped silently, Errors rejected (medium; pre-existing on r6, base and pre; round-6 finding 1 only partly fixed)
`dyn/n11-at-getter.pts`:
```ts
let reads = 0;
const counted = [{ get g() { reads += 1; return "g" + reads; } }];
console.log("at-getter", keys(new Headers(counted.at(0))), keys(new Headers(counted.find(() => true))), reads);
```
- **n7, r6, base and pre:** `at-getter = = 0`.
- **Node:** `at-getter g=g1 g=g2 2`.

`dyn/n12-at-error.pts` passes `new Headers(errs.at(0))` with a TypeError in a `{ message: string }[]`:
- **All four CLIs:** `at-error threw Expected Headers | Record<string, string> | [string, string][], got TypeError`.
- **Node:** `at-error message,stack=boom,fine`.

Other forms:
- **`n10`:** `pop`, and `find` of a DOMException, fail the same way.
- **`u01`:** `any` holding a getter object gives empty headers (Node `g=g1`), and `any` holding a DOMException throws. Same on all four CLIs.
- **Forms that work:** index reads (`n07` idx lines) and the same `at`/`find` values inside a RequestInit/ResponseInit literal (`n10` req-at-getter, `n13`).

Cause (`dyn/n09-two.n7.c`): `errs[0]` takes the new path (`pts_value_is_program_object(headers) && !pts_value_instance_of(...) ? pts_headers_from_object … : pts_value_convert`). `errs.at(0)` becomes `pts_value_convert(arg_2, &pts_check_9)`. The checked case (`!trustsDynamic && prepareCheckedUnion`) comes before the new `copiesFetchInit` case in `convert`, so these values never reach `dynamicHeadersInit`.

### 3. Library Request/Response objects become headers from their own fields (low; pre-existing since H16)
`dyn/n01-request-typed.pts`: `const typed: { url: string; method: string } = new Request(url, { method: "PUT" }); new Headers(typed)`.
- **n7, r6 and base:** `typed method,redirect,url=PUT,follow,http://example.com/notes`.
- **pre:** PTS1001.
- **Node:** `typed =`. These properties are prototype getters in Node, not own properties.

`n02` (Response gives `statustext,url`) is the same. The element-read forms `m01`/`m02` segfaulted on r6 and now show the same divergence on n7.

## What held (n7 matches Node)
- **Round-6 replay (`replay6/`, 93 probes):**
  - All 10 crash probes now run and match Node (c04–c07, c10, c12, c13, u01, u02, u08), plus i03.
  - The ResponseInit diagnostic probes now run and match Node (e06, f01, f03, g01, g02, g07).
  - The other probes are unchanged from r6; five differ only in stack-frame line numbers.
- **Rounds 1–5 (`replay-old/`, 99 probes):** outputs, diagnostics and exit codes identical to r6.
- **Dynamic HeadersInit flows (`dyn/k01`, 13 lines):**
  - a generic function, a generic class method, `await`, an async call, an optional chain
  - `.par`-built elements, `.par` Headers construction
  - frozen elements, a mixed union array, a `HeadersInit[]`
  - getter order and a single getter read, case-variant order, present and absent undefined

  r6 and base segfault on this file. It is also clean under TSan and the strict publication checker.
- **`dyn/t03`:** tuples of pairs (element, `find`, Request, Response), frozen Headers, a frozen Headers subclass and frozen pair arrays. **`m03`:** Headers subclasses. **`m10`:** subclass fields.
- **`dyn/p01`:** dynamic RequestInit/ResponseInit copies from an element, `find`, `at` and `Response.json` read in Node's order (`body0 headers method redirect` / `headers status statusText`), each once.
- **`resp/q01`:** status 99/600 RangeError, fractional status, case order, `Response.json` content-type, undefined fields, pairs, a Headers object. **`q02`:** serve handlers returning Responses from ResponseInit variables, elements, `find`, getters and `Response.json` (r6 and base reject these with PTS1001).
- **`mayBeError` (`err/r02`):** `this` in an Error base class, generic Error classes and their parents, a `Holder<T extends Error>`, AggregateError/SyntaxError subclasses, interface stores, generic functions. 10 lines match Node. `r03`: casting an Error to a non-Error class throws on every CLI, so `mayBeError` returning false there is safe.
- **Copy skip (`copy/c01`):** spread, present-undefined (RequestInit and ResponseInit) and nested literals give Node's `JSON` and `Object.keys`. `a06`, `a09` and `a10` match.
- **`resp/q04`:** records passed through a `HeadersInit` parameter keep their identity and mutations.
- **Performance (`perf/callgrind.txt`):**
  - `pname`: n7 110,886,527; base 110,885,117; r6 114,885,184.
  - `perfopt`: n7 728,854,104; base 724,857,147. This +4.0M is the `pts_storable` arm the disposition already records.
  - `preqlit` (Requests and Responses built from literals): n7 116,111,747; base 120,554,922.

## Not findings (pre-existing or out of scope)
- **Missing `stack` and numeric fields (`m07` drops `n=5`) in headers:** known from earlier rounds.
- **Assigning a DOMException's name doesn't throw (`r02`):** C383, H29.
- **Checked casts and the checked `any` boundary (`r03`, and the parent's r06):** by design (D-070).
- **http library (`q01`, `q03`):** Response doesn't reject a `statusText` containing a newline or a body with status 204, and `Response.redirect`/`Response.error` don't exist. These belong to an http-library task, not H16.
- **Clean PTS1001s, not H16:** tuple to `[string, string][]` and a frozen literal as `Record` (`t02`); RegExp, closure and AbortSignal structural conversions (`m04`, `m05`, `m08`). H29.


## Parent disposition (2026-12-08)

### Finding 1: confirmed, fixed where the value holds the dictionary

`objectCast` now copies a RequestInit or ResponseInit up front only for an argument of a call or `new` of something a pts: module declares (`readsFetchInit`: `new Request`, `new Response`, `fetch`, `Response.json`). It uses the new `isDeclaredInPtsModule`; the existing `isDeclaredInPtsLib` matches only the `.d.ts` declarations, and with it the first attempt never fired. Anywhere else, a value that provides or optionally holds the dictionary is the object itself: the interface or relaxed cast, as on `8b025195d`.

A copy is still made in two cases:

- the value doesn't hold the dictionary in the same representation (a headers object, `body: string` against `string | null | undefined`, `body: null`);
- tsc's type of the value declares one of the dictionary's fields by an accessor (`accessorProvides`), because the relaxed cast's program-wide check rejects a getter behind an optional field, naming an objectN.

Without the second case, `const ri: RequestInit = getterVar` and a `RequestInit` parameter given that variable were the long PTS1001 again.

`Request` and `Response` in `pts/lib/http.pts` now read each dictionary member once, into locals, in Node's order. Request read `signal` twice and in its own order before.

Parent replay of `copy/`: a04 `changed changed`, a07 `208 frozen true`, a11 `true 211`, b03 `threw TypeError` and b05 `202 true` match Node. `run/fetch_init_identity.pts` (7 lines) is RED on `745b645b2` (callee change, frozen, identity, class) and GREEN now; Node 24 prints the same lines.

**Recorded, not fixed (C384, intentional; H29 for a relaxed cast that could carry them).** a05, a08, b01, b04, c02 and c01's res-getter-timing still hold a copy made where the value converts. Callee changes, later changes to the original, frozen-ness, identity and a getter's later reads are then not shared with that place; Node shares them. These programs were PTS1001 before H16. Two alternatives were rejected:

- refusing these conversions (as kept array copies are refused, D-094) would reject the common `post(url, opts)` wrapper;
- widening relaxed casts to multi-member optional unions changes every relaxed cast in the language.

### Finding 2: confirmed, fixed

The dynamic-HeadersInit case in `convert` now comes before the checked cases (`isCheckable`, `prepareCheckedUnion`, `isDynamicSource`), so `at`, `find`, `pop` and `any` reach `dynamicHeadersInit` as index reads do. Parent replay against Node:

- n10: getters run (`g=g1` … `reads 5`), Errors and DOMExceptions are accepted, and frozen and class objects match;
- n07 and u01 likewise;
- n12: `at-error message=boom`.

The one difference left is the missing `stack` header, already recorded in earlier rounds.

### Finding 3: confirmed, recorded (C385, H29)

A pts: library object (Request, Response) given where headers go is walked as its own string fields. Node has only prototype getters, so it gives no headers. The runtime's descriptors don't mark library classes, and the static path doesn't distinguish them either. This dates from H16's header walk; before H16 it was PTS1001. Low severity: it needs a library object typed as a structural headers interface.
