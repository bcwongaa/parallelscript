# H16 review 3 — not ready

2026-12-08. Review of `ab9ee1ec1` (exact RequestInit copy and header property order). Verdict: **NOT READY**. One finding, correctness. The follow-up in this commit is not acceptance. Do not tick H16.

Probe archive: `h16-review3-probes.tar.gz` (sources and transcripts; no private key). The parent reproduced the finding before the follow-up.

## Review

**NOT READY.** `ab9ee1ec1` fixes the four review-2 failures. One new correctness bug remains in `pts_headers_from_object`: an `Error` (including a subclass) used as a headers object gains a `name` header that Node does not have.

Focused tests: `GOMAXPROCS=4 go test -count=1 -timeout 15m ./pts/tests/ -run 'TestRun/request_init|TestErrors/request_init'` → `ok` in 2.512s.

## Finding — Error instances copy `name` into the headers

`pts/runtime/src/map.c` (the string-field arm of `pts_headers_from_object`, as of `ab9ee1ec1`). The walk copies every `PTS_FIELD_STRING` on the descriptor. `Error`'s descriptor includes `name` (`pts/runtime/src/error.c`). A subclass's field table lists inherited fields, so `name` is on the instance the walk sees. `Object.keys` skips that slot (`pts/runtime/src/dynamic_methods.c`, offset `< sizeof(pts_error)`). The walk did not, then `Headers` does `Object.keys` on the record it already filled (`pts/lib/http.pts`), so the extra key sticks.

Input (`hunt-err2.pts`): `class Bag extends Error { z = "1" }`, `stack` set to `"fine"` so Node's header value is legal, static type `{ message: string; z: string }`. A second instance is constructed with `cause: "because"`. `name` is not part of either static type.

PTS, on `ab9ee1ec1`:

```
keys z
name-prop "Error" "boom" "fine"
hdr "boom" "Error" "1" null null message,name,z
cause-hdr "because" "Error" cause,message,name,z
```

Node:

```
keys z
names stack,message,z
name-prop "Error" "boom" "fine"
hdr "boom" null "1" "fine" null message,stack,z
cause-names stack,message,cause,z enum z
cause-hdr "because" null cause,message,stack,z
```

`get("name")` is `"Error"` in PTS and `null` in Node. `Object.keys` on both is only `z`. Node's own names are `stack,message,z` — `name` is on `Error.prototype`, not an own property, so `Headers` never appends it. Node's WebIDL record conversion uses `Object.getOwnPropertyNames` (own, including non-enumerable). `message` and `cause` are own. `name` is not, until a program assigns it.

This is a regression of the concrete walk. The previous CLI (`/tmp/h16-review2/pts`), which copied the static fields only, printed `hdr "boom" null "1" null null message,z` and `cause-hdr null null message,z`. `message` was already copied because it was in the static type. `name` was not. Cause is the walk doing the right thing: Node's `Headers` does include the own, non-enumerable `cause` (`"because"`). A fix that skips every error offset the way `Object.keys` does would drop `message` and `cause` and miss Node. The field to leave out is `name`.

`stack` is also absent in PTS (`null`) and present in Node (`"fine"`). That one is not this finding. `stack` is a getter on the method table, not a field-table entry, and the previous CLI omitted it too.

## What held

Replayed on the reviewer's CLI against a fresh Node run. Findings A–D of review 2 match Node:

- Exact and class-exact getters: `body1 headers2 method3 redirect4 signal5`, body `"b1"`, signal once.
- Header case order `"2, 1"`, impure getters `z1 a2`, Response `204 "1, 2"`.
- Getter plus an extra field: `extra-get POST kept null`, no `objectN`.
- Spread then a headers object: `spread-data POST kept 1 null`.

Also matched Node: class and subclass case order, prototype getters omitted, frozen objects, a getter that throws, a getter that writes a later case-variant, two `Request`s, wrapping an already-copied `RequestInit`, present `undefined`, union case order, an existing `Headers`, and a pair array. Derived `body: null` is still PTS `""` and Node `"keep"`.

## Not findings

- Numeric own fields are still omitted. `header_set_value` only stores strings, and the `default` arm skips `PTS_FIELD_NUMBER`. `get("n")` was already `null` on the previous CLI.
- A fresh headers literal with getters is still PTS1001 `methods and accessors in hash-map objects`.
- A class value passed straight to `headers` is TS2322 (no index signature). The interface annotation is the path that runs.
- `Symbol` keys are PTS1002. An uninitialized `string` field is TS2564.
- An invalid header name still runs both getters before `append` throws. Node does the same.
- `stack` on an Error, as above. Not introduced by `ab9ee1ec1`.

## Follow-up in this commit (not acceptance)

The name an error is born with is one immortal string per native class (`Error`, `TypeError`, and the rest). `pts_headers_from_object` skips the field at `offsetof(pts_error, name)` when the instance still holds that string. `message` and a present `cause` are still copied. A store of a string property named `name` goes through `pts_error_copy_name`, which copies the immortal string and returns every other string as it is. That covers a direct store and a store through `{ name: string }`, including assigning another error's name.

`request_init_shape.pts` locks `err-name null "boom" "1" null`, `err-cause "because" null`, `err-own "Custom"`, `err-field "Bag"`, `err-literal "Error"`, `err-alias "Error"` and `err-iface "Error"`. Parent replay of those lines matches Node. Focused `TestRun/request_init` and `TestErrors/request_init` passed, as did `go test ./pts/cgen/`. This is not the four-job suite. The suite on `8e7e9b3e4` does not include `ab9ee1ec1` or this follow-up and does not accept H16. **CI: pending**, not polled.

This does not accept H14, H14c, H14c2 or H09. Do not pop the H14 stashes. Do not tick H09b5c.
