# H16 review 9: not ready

Review of `a302033b4` (the review-8 follow-up) by a fresh `reviewer` subagent (claude-opus-5-5), 2026-12-09. Its report follows verbatim, apart from this header. Probe archive: `h16-review9-probes.tar.gz` (332 members, `h16-review9/MANIFEST.txt`, `replay.sh`; no private key). The parent's disposition follows the report.

The required four-job suite on `a302033b4` (snapshot `/tmp/h16-snap4`) passed: exit 0, **6,996 pass / 414 skip / 0 fail**, ten packages PASS, corpus **264 / 36**, empty stderr, 58,414 snapshot files unchanged. This suite does not accept H16.

## Report

NOT READY

`a302033b4` doesn't break memory safety: I found no path where a relaxed cast stays unchecked. But its new swap makes programs compile with silently wrong values that `390086b52` (n8) refused. A related wrong value that H16 itself introduced is still present.

Tags below: n9 = `a302033b4`, n8 = `390086b52`, n7 = `745b645b2`, base = `ab9ee1ec1`, pre = before H16. Probe paths are under `/tmp/h16-review9/p/` and are packed in `/tmp/h16-review9/h16-review9-probes.tar.gz` (332 files, with `MANIFEST.txt` and `replay.sh`; no key material). I wrote two stray output files into the main checkout by mistake and deleted them; `git status` there is clean.

## Findings

### F1 (High, new in a302033b4): the swapped-in copy drops dictionary fields the value's type doesn't declare
`copyUnheldFetchInits` swaps in `adaptFetchInit`'s copy whenever the relaxed check fails. That copy reads only the fields of the value's static type: `propertyOf(ref, name)`, otherwise `ir.Absent` (`objects.go`, `adaptFetchInit`). So when the object that fails the check holds `method`, `body`, `redirect` or `status` without its type declaring it, n9 compiles and loses the value without any error. On n8 these programs were PTS1001.

| probe | Node | n9 | n8 / pre | n7 |
|---|---|---|---|---|
| `u/u02-undeclared-swap.pts`: `V = {headers?; note}`; `g = {note, method:"PUT"}` as V; a getter object of type V elsewhere | `relaxed PUT PUT`, `getter PATCH PATCH` | `relaxed GET undefined`, `getter GET undefined` | PTS1001 | – |
| `u/u03-subclass-getter.pts`: `Base` has no `method`; `Sub extends Base` has `get method()`; the same for ResponseInit `status` | `sub PUT PUT 1`, `rsub 202 202` | `sub GET undefined 1`, `rsub 200 undefined` | PTS1001 | – |
| `u/u05-undeclared-body.pts`: no getter anywhere; an object with `body: "data"` reaches V | `POST … data`, body `"data"` | `GET null undefined undefined`, body `""` | PTS1001 | same as n9 |
| `u/u08-…extra.pts`: the commit's own pattern (a getter for the declared `method`) plus another object with an undeclared `redirect: "manual"` | `extra PUT manual manual` | `extra PUT follow undefined` | PTS1001 | same as n9 |

- **Action at a distance:** in u02, the plain object `g` loses its `method` only because an unrelated getter object of type V exists somewhere else. Without that object (`u01`, "relaxed" line), n9 prints `PUT`.
- **Suggested fix:** in `copyUnheldFetchInits`, take the copy only if every dictionary member held (as a field or accessor) by any type in `concreteTypes(cast.from, …)` is declared by `cast.from`. Otherwise keep the report (naming the field), or read undeclared members by name at run time (DynamicGet plus a checked conversion).

### F2 (High, pre-existing since base, a regression of H16; in scope as "subtype-compatible options variables"): copies at reading calls drop undeclared fields
The same root cause hits `new Request`, `new Response`, `Response.json` and `fetch` whenever they copy a value whose type is narrower than the object it holds. This is a common pattern: a helper typed `(init: { headers?: HeadersInit })` that forwards its argument.

- **`u/u04-forwarding-param.pts`:**
  - Node and pre: `forward POST 1`, `respond 201 Created 2`, `forward-body "payload"`.
  - n9, n8 and n7: `forward GET 1`, `respond 200  2`, `forward-body ""`.
  - base: `GET`, but `201 Created`.
- **`u/u07-undeclared-variants.pts`:**
  - Node: `subclass POST 1`, `json-narrow 201 "Created"`, `signal true 2`.
  - n9 and n7: `subclass GET 1`, `json-narrow 200 ""`, `signal false 2`. Dropping `signal` means an abort no longer cancels the request.
  - pre: PTS1001.
- **`u/u01-undeclared-direct.pts`:** `new Request(url, v)` gives `direct GET` on base through n9; pre gives `PUT`.
- **`u/u06-fetch-forward.n9.c`:** in the emitted C for `fetch` inside such a helper, `method`, `body`, `redirect` and `signal` are all set to `PTS_VALUE_ABSENT`.
- **Suggested fix:** the same as F1. For an open source type (an interface, or a class that has subclasses), read undeclared dictionary members at run time.

### F3 (Medium, regression of 390086b52 that a302033b4 doesn't fix): relaxed casts rebuilt by `convertedResult` never take their copy
`sameType` (lower.go:3889) calls `convertedResult`, which rebuilds every non-`FromResult` interface `ClassCast` from `cast.X`. The registered cast is then no longer in the code (`!live`), so the copy is never taken and the old diagnostic stays. That diagnostic prints the full RequestInit structure and `{get method: (object4) => string; …}`.

- **`d/d01-as-in-conditional.pts`** (`c ? (plain as RequestInit) : full`): Node and n7 print `as-cond PUT`; n9, n8 and pre give PTS1001 at 9:22.
- **`d/d03-as-logical.pts`** (`(plain as RequestInit) || full`): n7 runs and matches Node; n9 gives PTS1001 at 8:13. The array-literal and `??` lines from the same probe are fixed in n9.
- **Suggested fix:** in `convertedResult`, return `x` unchanged unless `cast.X` is an iterator `Result` class. Alternatively, move the relaxed cast's registration to the rebuilt node.

### F4 (Low, new): the Response constructor's `bodyType` parameter is visible to programs
In `j/j02-json-errors.pts`, `new Response("x", undefined, undefined, "text/html")` gives content type `text/html` on n9. Node ignores the extra arguments and gives `text/plain;charset=UTF-8`; n8 rejects the call with TS2554. The existing third parameter, `received`, is exposed in the same way. A module-private factory would hide both.

### F5 (Low, pre-existing, H16's diagnostic scope): a conditional of a variable and a literal names an objectN
In `d/d06-cond-var-literal.pts`, `const c: RequestInit = flag ? plain : { method: "DELETE" }` with no getter anywhere gives `PTS1001: converting object5 to {method: string; note: string} | {method: string}`. pre and n7 give the same.

## What held
- **Swap soundness:** a cast gets its copy only while it is still in the code, and every other relaxed cast is still checked. These all compile and match Node, apart from C384 copy timing:
  - conditionals and `??` (`s01c1`, `s01c3`);
  - generic function and class instances (`s02`);
  - generators, async functions, async generators, closures, and `yield`/`await` inside the value (`s03`, `s11`);
  - array literals, returns, default parameters, class fields, members, Map entries, assignments, optional unions (`s04`);
  - `.par` and `parallel` (`s06`);
  - static blocks, getters and setters, object-literal methods, `switch`, `for`, try/catch/finally, labels, destructuring defaults, IIFE, comma, `as`, `satisfies` (`s07`);
  - casts across modules (`s08mod`), interfaces with class-getter sources (`s09`), defaults in arrows, methods and constructors (`s10`).
  The differences from Node in `s05` (arr2), `s09` (status) and `s10` (class/default order) are C384 timing.
- **The copy that isn't taken leaves no trace in the C:** the n8 vs n9 diff of `e/e01-identity` and `e/e02-gen-noswap` shows only the `Response.json` change and shapes renumbered. No extra diagnostics.
- **Response.json** (`j01`, `j02`) matches Node for:
  - each member read once in Node's order, for literal, exact-getter, class, view, undefined and undefined-variable inits;
  - the read order against `toJSON`;
  - the TypeError for data with no JSON text coming before the RangeError, and the RangeError after serialization;
  - a throwing getter, a cyclic structure, `NaN`, and status 65736 wrapping to 200;
  - the content-type rules for Headers objects and pairs with any capitalization, and for `null` data.
- **Suite and replay:** the parent's suite on n9 passed (all ten packages, 0 failures). Six replayed review-8 probes match the parent's recorded n9 outputs.

## Not findings
- **C384 timing (recorded):**
  - `j01` via-view;
  - the `j02` throwing getter, which throws at the declaration when it is declared outside the `try`;
  - `f01`/`f02` identity, where n8 gave PTS1001.
- **Union and conditional PTS1001s, pre-existing, H29 class:** `s01c2`, `s01c4`, `d04` and `d07`.
- **http library, pre-existing:**
  - statusText isn't validated (Node: `Invalid statusText`, ByteString error);
  - status 204, 205 or 304 with a body is accepted (Node: TypeError) (`j03`);
  - the wording of the header-name error.
- **Not H16, but a compiler crash worth recording:** `j/j04-maybe-undefined.pts` and `j/j05-narrowed-undefined-user.pts` fail with PTS9001 (the generated C doesn't compile). The trigger is a `const` narrowed to `undefined` passed to an optional object parameter. pre and a user-defined interface fail the same way.

## Parent disposition (2026-12-09)

Parent probes: `h16-review9-parent-probes.tar.gz` (107 members, `parent9/README.txt`; no private key).

### F1 and F2: confirmed, fixed (C388)

The parent's RED is `run/fetch_init_undeclared_members.pts` on `a302033b4`. Without its last block (which F3 stops from compiling), nine of nine lines are silently wrong, for example:

- `forward GET 1 ""` where Node prints `forward POST 1 "payload"`;
- `signal false 3` where Node prints `signal true 3`;
- `narrow GET follow undefined undefined ""` where Node prints `narrow DELETE manual DELETE wide "wide"`.

`adaptFetchInit` now reads a dictionary member that the value's type doesn't declare by name at run time: `DynamicGet`, then the usual conversion to the field's type, which is checked, and for `headers` goes through the header walk. It does this for an interface or a non-shape class, since an object of either may hold more than its type declares. Only a literal's own shape still leaves such a member absent: its objects are its layout.

The reads keep Node's order. One copy now serves the reading calls (`new Request`, `new Response`, `Response.json`, `fetch`) and the relaxed casts that take their copy. The relaxed cast it replaces found the same members through `pts_optional_get` (D-066).

`u06`'s C now reads `body`, `method`, `redirect` and `signal` with `pts_dynamic_get` and a check, where `a302033b4` stored `PTS_VALUE_ABSENT`.

Not taken: the reviewer's first option, refusing the copy when another object holds an undeclared member. Node reads those members, and pre-H16 relaxed casts did too.

### F3: confirmed, fixed (C389)

`convertedResult` now rebuilds a cast only when its operand is an iterator result's object, the one case where `interfaceCast` returns something different. Any other cast stays the node a relaxed cast registered, so `copyUnheldFetchInits` finds it. The `as-operands` line (`c ? (plain as RequestInit) : full`, `(plain as RequestInit) || full`) was two PTS1001s on `a302033b4` and now prints `PUT PUT G`, as Node does.

### F4: confirmed, fixed (C390)

The `bodyType` parameter is gone. `Response.json` checks the status first, through the new `responseStatus` helper that the constructor shares. Node also checks the status before it fills the headers. It then builds the headers, adds `content-type: application/json` if they have none, and passes a plain dictionary to the constructor.

`j02`'s four-argument `new Response` is TS2554 again, as on `n8`. The third parameter, `received`, is visible in the same way. It predates H16 and belongs to the http library (fetch builds received responses with it); it is not changed here.

### F5: the diagnostic is fixed (C391); the conversion stays H29

The "converting … to …" diagnostic in `unions.go` now writes both types with `typeForDiagnostic`, so a shape appears as its fields, not as `object5`. That function now also parenthesizes function members the way `Union.String` does.

`errors/request_init_conditional_literal.pts` locks the message. It names `object5` on `a302033b4` and gives the fields now. The literal's shape is RequestInit's copy shape, because the literal is lowered against its contextual type.

Converting that conditional is the union and conditional class the reviewer already listed (`s01c2`, `s01c4`, `d04`, `d07`), H29.

### Not H16: recorded (C392 → H29)

`j04` and `j05`: a `const` narrowed to `undefined` and passed to an optional object parameter gives PTS9001, because the generated C doesn't compile. `pre` and a user interface fail the same way.

### Replays

- **Review 9's 41 probes on the follow-up (`n10`):**
  - 10 now match Node: `u01`–`u05`, `u07`, `u08`, `d01`, `d03`, and `s08mod/lib.pts`, which had no earlier run.
  - `j02` stops at TS2554 (F4).
  - `e01` and `e02` (emit-c probes) now also run and match Node.
  - `u06`'s C reads the members (above).
  - 15 still differ from Node, unchanged from `n9`:
    - 13 are C384 timing, the H29 union class, or http-library behaviour that the reviewer listed under "not findings";
    - `s06`'s differing line uses ParallelScript's `parallel`, which Node can't run;
    - `t00` is the reviewer's copy of `fetch_init_relaxed_getters` and has no Node run.
- **Emit-c, the 60 fetch-API programs and the two new tests:**
  - Against a CLI with HEAD's lowering and the new `http.pts`, only five existing tests differ: `fetch_init_identity`, `fetch_init_relaxed_getters`, `request_init_shape`, `request_init_variables` and `response_init_variables`. Each now reads undeclared members with `pts_dynamic_get` (13, 20, 20, 48 and 5 reads, in that order) where it stored absent values. Everything else in the diff is renumbering.
  - Against `a302033b4` itself, every `pts:http` program also has `Response.json`'s 13 new lines.
