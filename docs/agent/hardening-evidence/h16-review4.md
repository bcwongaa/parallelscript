# H16 review 4 — not ready

2026-12-08. Review of `70a60bca9` (omit an Error's default name from headers). Verdict: **NOT READY**. Three findings, all correctness. The follow-up in this commit is not acceptance. Do not tick H16.

Probe archive: `h16-review4-probes.tar.gz` (44 members; no private key). The parent reproduced the three findings before the follow-up: the new lines of `request_init_shape.pts` failed on `70a60bca9` with `err-opt` / `err-any` / `err-bracket` / `err-assign` / `err-assign-type` printing `null`, `err-no-msg` printing `null ""`, and `err-dom` / `err-dom-abort` printing the name and the message.

## Review

**NOT READY.** `70a60bca9` does fix the review-3 finding for a direct store, a required `{ name: string }` store, and every native `Error` subclass that never assigns `name`. Assigning another error's still-default name through `any`, a bracket write, `Object.assign`, or `{ name?: string }` does not. The header walk still sees the immortal and drops `name`, which Node keeps. `new Error()` with no message also gains a `message` header Node does not have, and `DOMException` still contributes `name` and `message`.

`pts/cgen/classes.go` `fieldStore` wrapped `pts_error_copy_name` only when `field.Name == "name" && field.Type == ir.String`. `pts_storable`'s string arm returned the same pointer, and `pts_object_assign` writes through that set. An optional property is `string | undefined`, so the guard did not wrap it; `pts_optional_set` stored the original pointer. `pts_error_init` stores the static empty string when the message argument is omitted, and the walk copied it. `DOMException`'s constructor assigns the program's `"Error"` literal, which is not the immortal, so the pointer skip did not fire, and `super(message)` installs an own message.

## Findings

### 1. A default name stored without a copy is still not a header

`class Bag extends Error { z = "1" }`, `src` never assigned a name, target `stack = "fine"`.

| store | PTS on `70a60bca9` | Node |
|---|---|---|
| `(err as any).name = src.name` | `null "boom" "1"` | `"Error" "boom" "1"` |
| `(err as any)["name"] = src.name` | `null "boom" "1"` | `"Error" "boom" "1"` |
| `err["name"] = src.name` on a typed Bag | name reads `"Error"`, header `null` | `"Error"` |
| `Object.assign(err, { name: src.name })` | `null "boom" "1"` | `"Error" "boom" "1"` |
| `Object.assign(typeErr, { name: otherType.name })` | `null` | `"TypeError"` |
| `function setOpt(e: { name?: string }, n: string) { e.name = n }` with `src.name` | name reads `"Error"`, header `null` | `"Error" "boom" "1"` |

The same optional setter with `"Custom"` or the letters `"Error"` already matched. `{ name: string | undefined }` does not compile (`PTS1001`).

### 2. `new Error()` with no message still has a message header

PTS `null "" null` with keys `message`. Node `null null null` with keys `stack`. `Object.hasOwn(new Error(), "message")` is false. `new Error("")` and `err.message = ""` are `""` on both and are not this finding.

### 3. `DOMException` still contributes `name` and `message`

PTS `dom "Error" "Error" "boom"` and `dom-abort "AbortError" "AbortError" "boom"` (property name, header name, header message). Node `dom "Error" null null` and `dom-abort "AbortError" null null`. `getOwnPropertyNames` is `stack`. Assigning `name` or `message` throws TypeError in Node. Property reads stay `"Error"` / `"AbortError"` and the message text.

## What held

`hunt-err2`: PTS `hdr "boom" null "1" null null message,z` and `cause-hdr "because" null cause,message,z`. Node adds `stack` `"fine"` only. Native classes and subclasses that never assign `name` have header name null. Direct stores, `{ name: string }`, field initializers, `Object.assign` of the letters `"Error"`, an optional setter with `"Custom"` or the letters `"Error"`, plain objects, and a frozen error that never assigns `name` match. `cause` `"because"`, `""`, and `undefined` (`"undefined"`) match. `request_init_shape.pts` printed all 26 previous expect lines. A–D of review 2 were not re-reported.

## Not findings

`stack` is still null in PTS and `"fine"` in Node. Non-string `cause` and `AggregateError.errors` are still omitted (`header_set_value` only stores strings). `{ cause: { toString() { return "obj" } } }` is still PTS9001 on this CLI and on `/tmp/h16-review3/pts`. Derived `body: null`, platform RequestInit getters, `{}`, ResponseInit, spread-plus-accessor, and `items: []` were not re-opened.

## Follow-up in this commit (not acceptance)

A store of a string copies it when it is a born-with name or the omitted-message sentinel, and returns every other string as it is. That copy is in `pts_error_own_string` (every direct `string` field), in `pts_storable`'s string arm (a dynamic write, a bracket write, and `Object.assign`), and at the start of both `pts_optional_set` paths (`{ name?: string }` is a `pts_value`, so the string arm never sees it). `pts_error_init` still stores the sentinels. The header walk still skips a default name, and now also skips an omitted message and both slots when the type chain is named `DOMException`.

`request_init_shape.pts` locks `err-opt "Error" "boom" "1"`, `err-any`, `err-bracket`, `err-assign`, `err-assign-type "TypeError"`, `err-no-msg null null`, `err-empty-msg ""`, `err-msg-copy ""`, `err-msg-any ""`, `err-dom "Error" null null` and `err-dom-abort "AbortError" null null`. Parent replay of those lines matches Node. Focused `TestRun/request_init` and `TestErrors/request_init` passed, as did `go test ./pts/cgen/` and the sanitizer runtime tests `error_test.c`, `object_test.c`, `dynamic_test.c` and `map_test.c`. This is not the four-job suite. The suite on `8e7e9b3e4` does not include `70a60bca9` or this follow-up and does not accept H16. **CI: pending**, not polled.

This does not accept H14, H14c, H14c2 or H09. Do not pop the H14 stashes. Do not tick H09b5c.
