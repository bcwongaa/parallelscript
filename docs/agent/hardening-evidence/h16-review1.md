# H16 review 1 — not ready

2026-12-08. Review of `4bf5af1a7` (`this.prop` narrowed from a resolving literal). Verdict: **NOT READY**. Six findings, all correctness. The follow-up in this commit is not acceptance. Do not tick H16.

Probe archive: `h16-review1-probes.tar.gz` (sources and transcripts; no private key). The parent reproduced each finding before the follow-up.

## Findings

1. Impure getters stored the wrong body. The copy evaluated a fresh literal in shape order. Node's Request reads body, headers, method, redirect, signal. An impure body getter therefore ran after headers and method, and the stored body was not `"b1"`.
2. A header whose value is present and `undefined` was omitted. Node stores the string `"undefined"` and lists the key. An omitted optional property stays absent.
3. While the call is still resolving, a sibling property initializer was widened to `string`. `cond ? "PUT" : "GET"` was not `"GET" | "PUT"`, so a getter typed as that union was TS2322.
4. Headers typed `{ a: string } | { b: string }` were PTS1001. Each member is a string-field object.
5. A class instance whose fields are subtypes of RequestInit's was the long essay blaming `body`. A subclass and a class getter were the same miss.
6. A getter that reads a sibling getter was PTS1001 (`string | undefined` to `string`). Inside a literal contextually typed as RequestInit, `this` is that interface, so the read was the optional field rather than the literal's getter.

## Follow-up in this commit (not acceptance)

Reads are bound in Node's order, then the object is built in shape order. `undefined` in a header record is the string `"undefined"`; an absent optional key is still skipped. A property assignment's sibling type is the initializer's regular literal type, not the widened symbol type. A union of string-field objects is copied field by field. A non-tuple class goes through the same copy, including an inherited field and a getter. A shape remembers the type it was first made from, and an accessor on that shape is read through that type.

`request_init_shape.pts` locks the six cases. The getter-trace line in `request_init_variables.pts` changes from `"method headers body "` to `"body headers method "`. The old line recorded the wrong read order. Node reads body, then headers, then method.

Focused run of those tests, plus `interface_getter_only`, `accessors_integers`, `object_functions` and `iterator_result_getters_inferred`, passed before this commit. `go test ./pts/lower/ ./internal/checker/` passed. This is not the four-job suite. The suite on `8e7e9b3e4` does not include this follow-up and does not accept H16. **CI: pending**, not polled.

## Recorded, not blockers

Platform RequestInit getters Node reads and this library does not declare (`cache`, `credentials`, `duplex`, `integrity`, `keepalive`, `mode`, `priority`, `referrer`, `referrerPolicy`, `window`) are not copied. A GET or HEAD with a body throws in Node and is printed here; that check belongs to `fetch`, not this copy. `{}` is not a HeadersInit; tsgo rejects that constituent, and the regression returns `undefined`. ResponseInit does not take this copy.

This does not accept H14, H14c, H14c2 or H09. Do not pop the H14 stashes. Do not tick H09b5c.
