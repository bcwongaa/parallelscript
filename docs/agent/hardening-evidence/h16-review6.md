# H16 review 6 — not ready

Review of `8b025195d` (the review-5 follow-up), by the `reviewer` subagent (claude-opus-5-5), 2026-12-08. Its report follows verbatim, apart from this header and the trailing session line. Probe archive: `h16-review6-probes.tar.gz` (2,150 members, `h16-review6/MANIFEST.txt`, `replay.sh`; no private key). The parent's disposition and follow-up are after the report.

## Report

NOT READY

The follow-up `8b025195d` itself is clean: I found no regression from the string flag or the new diagnostic in anything I ran. The verdict rests on two bugs inside H16's original scope, both present on `ab9ee1ec1` and on a build from before H16 started (`9f3382b8c7`, the parent of the first H16 commit `72185929b9`). The worst is a segfault for an optional header union. If you decide to move these to a follow-up task instead, the delta can be accepted: it has no blocking issue of its own.

The snapshot suite in /tmp/h16-snap has finished: exit 0, 6,992 pass, 410 skip, 0 fail (I only read /tmp/h16-suite-8b02.json and .done). Archive: /tmp/h16-review6/h16-review6-probes.tar.gz (2,150 members, MANIFEST.txt, replay.sh, no `PRIVATE KEY`). Paths below are relative to `h16-review6/` in the archive.

## Findings

### 1. A header object from a call result or element read is passed as HeadersInit without the copy: SIGSEGV (high; in H16 scope; not a regression)
`crash/u01-find.pts`:
```ts
import { Request, Response, Headers } from "pts:http";
const url = "http://example.com/notes";
const list = [{ z: "1" }, { z: "2" }];
const r = new Request(url, { method: "POST", headers: list.find((h) => h.z === "2") });
console.log("u01", r.headers.get("z"));
```
- **8b025195d:** no output, exit 139. The parent, `ab9ee1ec1` and `9f3382b8c7` all give exit 139 too.
- **Node 24:** `u01 2`.
- **Same crash on every CLI:**
  - `headers: list.pop()` (u02)
  - a Response with `find` (u08)
  - `headers: arr[0]` (c06), and `arr[0]` in a Response (c07)
  - `new Headers(arr[0])` (c04)
  - `list.at(0)` (c12): tsc itself types this `{ z: string } | undefined`
  - `new Headers(list[i])` (c13)
- **Emitted C:**
  - u01: `pts_tmp5->headers = pts_fn_Array_find(list, (&pts_static_arrow));` with no record copy. The ternary form (u04, which works) goes through `pts_headers_from_object`.
  - c04: `pts_array_element(arr, 0.0)` is passed straight to `pts_fn_http_Headers_constructor`.
- **gdb on c04:** `has_array_index_key (table=<pts_str_29_storage>)` at `pts/runtime/src/map.c:578`, called from `pts_record_iterate` and the Headers constructor (`pts:http:91`). The shape's string field is being read as the record's table, so this is type confusion.
- **Related, not a crash** (c10): `new Request(url, inits[0])` with `inits = [{ method: "POST", headers: { a: "1" } }]` throws `TypeError: Cannot read property headers of Object as Headers | ...: it is declared {a: string}`. Node prints `c10 POST 1`. Same on all four CLIs.
- **Forms that work:**
  - an optional parameter (u03), a ternary (u04), a tuple element (u05)
  - `new Headers(list.find(...))` (u07), `Map.get` (c08)
  - `for...of` (c11), `Record<string, string>[]` (c14)
  - a `string | undefined` body from `.at()` (u06)
- **Root cause:** not established. I suspect `toUnion`'s union branch in `pts/lower/unions.go` returns a bare `ToUnion` before `headersInitValue` runs, but I have not verified that.

### 2. ResponseInit diagnostics still print internal `objectN` names (low; in H16 scope; not a regression)
- **g07:** `new Response("x", { status: 203, get statusText() { n += 1; return "t" + n; } })`
  - 8b025195d: ``PTS1001: using a `object4` as a `{headers?: ...; status?: ...; statusText?: ...}`, whose `headers` it doesn't provide with the same types, is not supported yet``. It also blames the wrong field: the literal has no `headers`.
  - Node: `g07 203 t1 1`.
- **f03 / g01:** a variable `{ status: 201, get statusText() {...} }` (or `get status()`) passed to `new Response`. 8b025195d: ``... when it may refer to a `{get statusText: (object4) => string; status: number}` ...``. Node: `response-var-getter 201 made1 1` / `g01 201 1`.
- **Other CLIs:** byte-identical messages on the parent, `ab9ee1ec1` and `9f3382b8c7`.
- **Scope:** review 1 recorded "ResponseInit does not take this copy", so you could reasonably scope this out. I list it because you asked about ResponseInit diagnostics specifically.

### 3. Small per-store costs compared with `ab9ee1ec1` (low, non-blocking; regression of this commit, far below the parent's)
Callgrind instruction counts (`perf/callgrind.txt`):

| probe | base `ab9ee1ec1` | parent | 8b025195d |
|---|---|---|---|
| perfsmall | 110,885,983 | 304,896,716 | 110,886,263 |
| perfopt | 724,858,055 | 1,076,854,535 | 728,854,135 |
| pname (plain `Person` class, fields `name`/`message`) | 110,886,375 | 304,897,077 | 114,886,519 |
| poptname (`{ name?: string }` store) | 384,857,828 | 704,849,675 | 402,857,843 |
| pdyn (`any` and bracket string stores) | 743,858,087 | 847,850,861 | 747,853,809 |

- **pname, +1 instruction per store (+3.6%):** every string store into a field named `name` or `message` on any class, not just Errors, now has the inline flag test. The emitted C shows `p->name = pts_error_own_string(...)`. When the receiver is a class that doesn't derive from Error, the store can't reach an Error's slot, so codegen could skip the test there.
- **poptname, +9 per store (+4.7%):** the call-site `pts_error_own_value` costs 5 and the `pts_storable` string arm costs 2.
- **perfopt and pdyn, +2 per store (about +0.5%):** this is `pts_storable`'s string arm, and it applies to fields of any name. perfopt's emitted C is byte-identical to base, so "other stores are the plain stores they were" holds for the emitted C but not for the runtime.

## What held (8b025195d matches Node)
- **Store paths into name/message (`flag/s02-stores.pts`, 18 lines):**
  - object, array and defaulted destructuring assignment
  - `||=` and `&&=`
  - `Pick`, `Partial`, an intersection, a generic class method, a closure, after `await`
  - parameter properties on Error and on a DOMException subclass
  - two-source `Object.assign`, `Object.assign` from a DOMException
  - field initialisers on DOMException subclasses

  The parent got 3 of these lines wrong, base 10.
- **Errors the runtime and library make (`flag/s05`, 18 lines):** `AbortSignal.abort()`, `controller.abort()` and `AbortSignal.timeout` reasons, `throwIfAborted`, `JSON.parse`, a null read, `new Array(-1)`, `Promise.any([])`, fetch failure, `URIError`, `AggregateError([])`, `new Error(undefined)` with and without a cause, `DOMException(undefined, …)`, `super(undefined)`, a spread argument, a flagged `cause`.
- **Union and setter-capable receivers (`flag/s10`):** match. Writes to a mixed-type field are rejected cleanly (PTS1001), so `fieldStore` can never wrap one value in both helpers.
- **No leak of the flag into other behaviour (`flag/s08`):** new and parent outputs are identical for equality, Map/Set/record keys, JSON, about 15 string methods, concatenation and append buffers, `repeat`, `toString`, Headers values, a non-name field holding flagged text, `.par` reads, and DOMExceptions made on worker threads.
- **NUL bytes and lone surrogates (`flag/s11`):** preserved through `pts_string_copy_inherited`.
- **Thread safety:** every write to a string's `flags` in `pts/runtime/src` happens on a fresh string before `pts_publish`, so the bit never changes after a string is published. `threads/t01` (DOMExceptions made on workers, inherited text stored on workers, a `parallel` call) matches Node and is clean under tsan, the strict publication checker and ASan/UBSan. The only report is an exit-time leak in `scheduler.c` `new_slot`, and the harness disables leak detection. `s02` and `s05` are also clean under sanitize and publication.
- **The new diagnostic never fires where code used to compile:**
  - Variables, generic identity, `Object.freeze`, optional chains, an IIFE in a spread, a variable in a spread, ResponseInit with a spread, and shorthand `headers` all still run and match Node (d01–d05, d08–d10, i01, i04–i09, s11).
  - The spread literals that used to print `object6` (e03, h05, j02 and the review-5 `diag-*`) now print the hash-map message.
- **Earlier rounds replayed:** all 99 unique probes from rounds 1–5 were re-run (`replay/`). Every output change between the parent and new moves toward Node, except `hunt-dom`'s `dom-set` line, where Node throws (C383).
- **Test quality (`mut/`):** six runtime mutants (each helper made the identity, the header-walk skip disabled, the DOMException mark removed) each fail `request_init_shape.pts`. The unmutated control passes 45/45 and 2/2.
- **Other H16 scope checks that match Node:** subtype-compatible variables and classes (e10, e15, f04, h03, c15), optional body/header unions (e14 headers, d05, u03–u06), RequestInit getters (e13, g04, h02, h07).

## Not findings (pre-existing; suggested owner)
- f01: `const ri = { status: 201, headers: { a: "1" } }; new Response("x", ri)` is a long PTS1001 that does name `headers`. It fails on base and pre-H16 too. A common pattern; a ResponseInit follow-up of H16, or H29.
- Header unions with pairs or Headers (e07, e08) and a union RequestInit (e09) are clean "converting … not supported yet" errors. H29.
- e14: Node adds `content-type: text/plain;charset=UTF-8` for a string body; PTS doesn't. An http-library item.
- A literal with a getter in a conditional or IIFE (e01, e02, i02), the `as Record<…>` cast's `object6` (j01), and the `satisfies` position landing on the property instead of the getter (j02). H29 / hash-map owner.
- `Object.hasOwn(dom, "name")` is true (s08), and assigning a DOMException's `name` doesn't throw (hunt-dom). C382/C383, H29.
- `Symbol.for` and adding a key to an `any` `{}` are unsupported by design.

Sources:
- [Node.js Headers / undici](https://github.com/nodejs/undici)


## Parent disposition (2026-12-08)

Both findings are in H16's scope and pre-existing (`9f3382b8c7`, before H16 started). Finding 1 is a memory-safety bug, so H16 is not accepted with it open. Finding 2 is fixed with it, and so is the reviewer's "not finding" f01: ResponseInit variables, which take the same machinery. Finding 3 is partly fixed. The delta `8b025195d` had no blocking issue of its own.

### Finding 1: confirmed, fixed

The parent replayed all 24 `crash/` probes. c04, c06, c07, c12, c13, u01, u02 and u08 exited 139 on HEAD, on `ab9ee1ec1` and on `8b025195d`. Root causes:

- `new Headers(arr[0])`, `headers: arr[0]` and `list.at(0)`: an element read where undefined goes is read dynamically (undefined past the end) and converted to the contextual `HeadersInit | undefined`.
- `list.find(…)` and `list.pop()`: the result is a dynamic value that the typed source is trusted to hold.

Both reach `convert`'s trusting case: "a dynamic value tsc types as the union that its typed source holds" became a bare `ToUnion`. A plain `{ z: string }` object is no member of HeadersInit (its record member is a hash map), so the Headers constructor read the shape's string field as a record's table (`has_array_index_key`, `map.c:578`).

`convert` now sends a dynamic value bound for a HeadersInit union, or for a union holding RequestInit or ResponseInit, through a copy instead (`copiesFetchInit`):

- **HeadersInit (`dynamicHeadersInit`):** an object of the program's (new builtin `ValueIsProgramObject`, `pts_value_is_program_object`) that is not the union's `Headers` is copied by the same header walk as a typed object. The walk calls getters and leaves out an Error's inherited name and message. A Headers, a hash-map object, a list of pairs or undefined converts as dynamic data does. The runtime's `convert_record` would have dropped a getter, so it is not used for these objects.
- **RequestInit and ResponseInit:** the dynamic copy (`dynamicConversion`), so `new Request(url, inits[0])` with a nested headers object (c10) works.

`run/request_init_element_headers.pts` (18 lines) is RED on HEAD (exit 139, no output) and GREEN now; Node 24 prints the same 18 lines. Every `crash/` probe now matches Node except c09, which tsc rejects (TS2345: an interface without an index signature is not a HeadersInit; Node runs the JS).

### Finding 2: confirmed, fixed together with f01

`adaptRequestInit` is now `adaptFetchInit`. `fetchInit` gives RequestInit's read order (body, headers, method, redirect, signal) or ResponseInit's (headers, status, statusText, checked against Node 24 with logging getters: `headers status statusText`). Its diagnostics name the dictionary, for example "ResponseInit's `headers` does not accept …".

f01, f03, g01 and g07 now run and match Node: `201 1`, `201 made1 1`, `g01 201 1` and `g07 203 t1 1`. `run/response_init_variables.pts` (8 lines) covers:

- a variable with a headers object, and getters in Node's order;
- a fresh literal's getter and an array element;
- an extra field, a class instance and an annotated optional type;
- `Response.json` with a variable.

On HEAD it stops at PTS1001, including one naming `object8`. Node prints the same 8 lines.

Not fixed: r06, `{ status: "201" } as any`. Node's WebIDL coerces the string, while PTS's checked `any` boundary throws TypeError (D-070). That is intentional.

### Found by the parent: H16's literal copy (regression of H16, fixed)

The emit-c sweep of this follow-up against `8b025195d` showed that a fresh RequestInit literal was copied a second time. `objectCast` copies RequestInit "even when the value already provides it", so the literal already built in the copy shape was copied again. That costs an allocation per Request built from a literal, and per Response once ResponseInit takes the copy. It also changes what the program sees: `const qi: RequestInit = { body: "b", method: "POST" }` printed `{"method":"POST","body":"b"}` with `Object.keys` `method,headers,body,redirect,signal` on `ab9ee1ec1`, HEAD and `8b025195d`. Node and `9f3382b8c7`, before H16, print `{"body":"b","method":"POST"}` and `body,method`.

`adaptFetchInit` now casts a value whose type is the copy's own shape as it is: its fields are already the dictionary's, and it has no getters to read in order. `response_init_variables.pts` locks `request-literal` and `response-literal`. In the sweep, every remaining difference from `8b025195d` is one of these:

- a `name`/`message` wrapper dropped for a class receiver that is not an Error;
- a literal copy that is gone;
- renumbered temporaries;
- a copy shape's descriptor lines (ResponseInit's copy shape is new).

### Finding 3: partly fixed

`fieldStore` wraps a store to a field named `name` or `message` only when the receiver may be an Error: an interface, or a class whose parent chain reaches a native error class (`mayBeError`). Callgrind, `ab9ee1ec1` against now:

| probe | base | now |
|---|---|---|
| `pname` | 110,886,191 | 110,881,515 |
| `perfsmall` | 110,885,707 | 110,881,250 |
| `perfopt` | 724,853,806 | 728,858,122 |
| `poptname` | 384,857,572 | 402,857,983 |
| `perr` | 2,268,643,180 | 2,215,611,950 |
| `pdyn` | 743,853,515 | 780,858,486 |

- **`pdyn`'s extra 33M** is all in glibc's `strcmp` (93M against 60M), in the field-name lookup of `pts_dynamic_set`. That count depends on where static strings fall relative to page boundaries. The `8b025195d` binary, whose C is identical, also measures 780,858,4xx here, while the reviewer measured 747,853,809. Without `strcmp` the difference is +4.0M: two instructions per dynamic string store in `pts_storable`'s string arm, as the reviewer found.
- **Kept, measured costs:**
  - `poptname`: `pts_error_own_value` at an optional store through an interface to `name` or `message`. `pts_optional_set_slow` converts a string slot only when the property has a check, so a `{ name?: any }` store needs the call-site copy.
  - The string-arm test for every dynamic string store, which can reach an Error's slot.

### Not findings

The parent agrees with the reviewer's list. j01 (`{ get z() {…} } as Record<string, string>`) is the general cast message, which prints an accessor shape as `object6`. That is H22's objectN work and not RequestInit's; the same literal with no cast now gets the hash-map message. C382 and C383 are already mapped to H29.
