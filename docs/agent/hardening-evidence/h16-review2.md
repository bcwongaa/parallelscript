# H16 review 2 — not ready

2026-12-08. Review of `9caaaa408` (RequestInit copied in Node's read order). Verdict: **NOT READY**. Four findings, all correctness. The follow-up in this commit is not acceptance. Do not tick H16.

Probe archive: `h16-review2-probes.tar.gz` (sources and transcripts; no private key). One member is named `keys.pts` because it calls `Object.keys`. The parent reproduced each finding before the follow-up.

## Review

**NOT READY.** `9caaaa408` fixes the six review-1 failures on the paths the new tests lock, and those tests pass (`GOMAXPROCS=4 go test -count=1 -timeout 15m ./pts/tests/ -run 'TestRun/request_init|TestErrors/request_init'`, `ok` in 3.205s). Four correctness bugs remain in this copy. The Node-order copy never runs when the value already looks like RequestInit, the header copy walks fields in name order, a getter plus an extra field is still the long `objectN` diagnostic, and spreading a plain object and then adding a headers object does not compile.

## Finding A — exact getter types skip the Node-order copy

`pts/lower/objects.go:1058` and `:1060`. `objectCast` returns `interfaceCast` when `unprovided` is empty or `holdsOptionally` is true, before `adaptRequestInit` at `:1072`. `providesProperty` (`:1584`–`:1588`) treats a getter as providing the field when `getter result == field type`.

Input (`/tmp/h16-review2/probes/order.pts`): a fresh literal, and the same on a class, whose getters are annotated with RequestInit's own types (`string | undefined`, `string | null | undefined`, `HeadersInit | undefined`, `RequestRedirect | undefined`, `AbortSignal | null | undefined`). Each getter increments a counter and the body returns `"b"+n`.

PTS:

```
exact POST "b4" 2 manual false method1 headers2 redirect3 body4 signal5 signal6
partial-exact POST "b3" 2 method1 headers2 body3
class-exact POST "b3" 2 method1 headers2 body3
```

Node (`order.mts`):

```
exact POST "b1" 2 manual false body1 headers2 method3 redirect4 signal5
partial-exact POST "b1" 2 body1 headers2 method3
class-exact POST "b1" 2 body1 headers2 method3
```

`adaptRequestInit` is the only place that binds reads in Node order. Exact result types make the value look like it already provides RequestInit, so the original getters stay on the object and `pts/lib/http.pts:249`–`:256` reads them in constructor order. The body is whatever the getter returns on that later call (`"b4"` / `"b3"`, not `"b1"`). Signal is read twice (`init?.signal !== undefined`, then `init.signal`) because it was not snapshotted. Unannotated getters still copy and match Node, so review-1 finding 1 is fixed only for narrower return types.

Replay:

```
PTS_HOME=/home/bryan/projects/parallelscript /tmp/h16-review2/pts run /tmp/h16-review2/probes/order.pts
/home/bryan/.local/node/bin/node /tmp/h16-review2/probes/order.mts
```

## Finding B — header copy uses name order, not creation order

`pts/lower/records.go:501`. `copyStringFields` walks `stringFieldObject` fields. Those fields are sorted by name in `shape` (`pts/lower/objects.go:73`) and `objectMembers` (`:229`). `Headers` then does `for (const name of Object.keys(init)) this.append(name, init[name])` (`pts/lib/http.pts:91`–`:92`). `append` lowercases the name, and `get` joins duplicates with `", "`.

Inputs:

1. `const varHeaders = { "x-a": "2", "X-A": "1" }; new Request(url, { method: "POST", headers: varHeaders })`.
2. Getters declared `z` then `a`, each `n += 1` and returning `"z"+n` / `"a"+n`.

PTS: `var-case "1, 2"`. Impure headers are `z2` and `a1`. Constant getters are called `a` then `z`.

Node: `var-case "2, 1"`. Impure headers are `z1` and `a2`. Constant getters are called `z` then `a`.

`Object.keys` on the same shapes is insertion order (`keys.pts`: `x-a,X-A,b` and `z,a`). The copy writes a new record in sorted field order, so case-variants combine in the wrong order and impure getters run in the wrong order and return different strings. A fresh literal `{ "x-a": "2", "X-A": "1" }` is a record in source order and matches Node (`"2, 1"`). Pair arrays match (`"1, 2, 3"`).

The same walk is any HeadersInit copy, not only `adaptRequestInit`. `new Response(null, { status: 204, headers: { "x-a": "1", "X-A": "2" } })` is PTS `"2, 1"` and Node `"1, 2"` (`response.pts` / `response.mts`). That is this copy, not ResponseInit taking the RequestInit adapter.

Replay:

```
PTS_HOME=/home/bryan/projects/parallelscript /tmp/h16-review2/pts run /tmp/h16-review2/probes/headers.pts
/home/bryan/.local/node/bin/node /tmp/h16-review2/probes/headers.mts
PTS_HOME=/home/bryan/projects/parallelscript /tmp/h16-review2/pts run /tmp/h16-review2/probes/impure-h.pts
/home/bryan/.local/node/bin/node /tmp/h16-review2/probes/impure-h.mts
PTS_HOME=/home/bryan/projects/parallelscript /tmp/h16-review2/pts run /tmp/h16-review2/probes/response.pts
/home/bryan/.local/node/bin/node /tmp/h16-review2/probes/response.mts
```

## Finding C — a variable with a getter and an extra field is the long `objectN` diagnostic

`pts/lower/objects.go:1060`, diagnostic at `pts/lower/optional.go:351`.

Input (`shape-min.pts`):

```
const o = { get method() { return "POST"; }, note: "kept" };
new Request(url, o);
```

PTS: compile error PTS1001. The checker did not emit TS2345. The message names `object4`:

```
using a `{method: string; note: string}` as a `{body?: ...; headers?: ...; method?: ...; redirect?: ...; signal?: ...}`, when it may refer to a `{get method: (object4) => string; note: string}` that holds `method` as another type, is not supported yet
```

Node (`shape-min.mts`): `extra-get POST kept null`. A variable is not excess-property-checked. `method` is POST. `note` is not a header.

The variable's static type is the interface `{method: string; note: string}`. `method: string` holds optionally against `method?: string | undefined` (`optional.go:309`–`:310`), and the extra field is not one of RequestInit's fields, so `holdsOptionally` is true. The relaxed cast runs, then `checkRelaxedCasts` sees the concrete shape's getter and rejects it. `adaptRequestInit` never runs. A getter variable with no extra field still copies, and a data-only extra field still copies. Adding both is what fails, and the diagnostic still contains an internal shape name.

Replay:

```
PTS_HOME=/home/bryan/projects/parallelscript /tmp/h16-review2/pts run /tmp/h16-review2/probes/shape-min.pts
/home/bryan/.local/node/bin/node /tmp/h16-review2/probes/shape-min.mts
```

## Finding D — spreading a plain object and adding a headers object does not compile

`pts/lower/objects.go:500` (`propertyValue` calls `convert`). The diagnostic is the default at `pts/lower/lower.go:1113`.

Input (`spread-data.pts`):

```
const plain = { method: "POST", body: "kept", note: "no" };
new Request(url, { ...plain, headers: { "x-n": "1" } });
```

PTS: PTS1001 `converting Record<string, string> to {x-n: string} is not supported yet` at line 5 col 42.

Node (`spread-data.mts.out`): `spread-data POST kept 1 null`.

`recordContext` (`objects.go:734`) sees HeadersInit, so the nested literal is lowered as a record. The spread literal does not become RequestInit, so its shape field type stays the nested object's own type `{x-n: string}`. `propertyValue` then converts the record to that object type and fails. The same spread into `function takes(o: { method: string; headers: { "x-n": string }; body: string })` compiles and prints `plain-fn POST 1 kept` (`spread-ctrl.pts`). `{ ...plain }` with no nested headers object also compiles and prints `spread-only POST kept null` (`spread-only.pts`). `{ ...extra }` where `extra` is only getters matches Node (`spread-get POST "b2" method1 body2`).

Replay:

```
PTS_HOME=/home/bryan/projects/parallelscript /tmp/h16-review2/pts run /tmp/h16-review2/probes/spread-data.pts
/home/bryan/.local/node/bin/node --input-type=module -e '...'   # transcript: spread-data.mts.out
PTS_HOME=/home/bryan/projects/parallelscript /tmp/h16-review2/pts run /tmp/h16-review2/probes/spread-ctrl.pts
```

## What held

Review-1, on the locked tests and these probes:

- Unannotated RequestInit variable and fresh literal: Node read order, body `"b1"`.
- Present `undefined` header is the string `"undefined"`; an omitted optional key stays absent, including unions `{a: string} | {b?: string}` and `{a?: string} | {b: string}`, and an empty object from that union.
- `"GET" | "PUT"` is not widened (locked `request_init_shape.pts`).
- Union `{a: string} | {b: string}` copies the present key.
- Class, subclass, and a narrow class getter copy.
- Sibling `this.method` inside a headers getter runs, and the getter's return type is the getter's.

Also checked, and they match Node or tsgo:

- Throwing body getter, fresh and annotated: log is only `body1`, error `boom`. Method and headers do not run.
- Body getter that assigns `this.method = "POST"`: request method POST, body `b`, source method POST, fresh and annotated.
- Pair duplicates. Mutation of the source record, object, or init after `new Request` does not change method, body, or headers.
- Derived omit of a method-only init keeps headers, redirect `"manual"`, body `"keep"`, and the signal. Abort after construction is visible. `signal: null` is not aborted and keeps body and headers. `signal: undefined` inherits and sees abort. A pre-aborted signal is aborted. `req.signal === controller.signal` is false, and a later `abort()` is visible. Fresh `body: null` is `""`. Fresh `signal: null` is not aborted.
- `shapeSource` does not call the wrong getter. Outside RequestInit: `a-A`, `b-B`, `d-D`, `e-E` (`shape-src.pts`). Around RequestInit: `first a-A`, `req POST r-POST`, `later q-POST l-L` (`shape-req.pts`).
- Class methods named `body`, `method`, or `headers`: TS2345 names that field. No `objectN`. ResponseInit `status: "nope"` is TS2322 against `number` (`diag.pts`).
- Response success path: status 201, statusText `Created`, header `1`, body `hi`.
- Spread of a getter object with no accessor written in the target literal matches Node's insertion order.

## Not findings

- Derived `body: null` is PTS `""` and Node `"keep"`. `pts/lib/http.pts:254` is `body !== undefined`, so null counts as present. That file is not in `9caaaa408`. Same bucket as GET/HEAD with a body, which belongs to `fetch` / the library, not this diff.
- Platform RequestInit getters this library does not declare (`cache`, `credentials`, and the rest). Not probed as a defect.
- `{}` is not a HeadersInit. tsgo rejects that constituent.
- ResponseInit does not take `adaptRequestInit`. The header reorder in finding B is the shared `copyStringFields` walk, which Response also uses.
- A spread plus an accessor written in the same literal is PTS1001 at `objects.go:574` (`methods and accessors in an object literal with a spread are not supported yet`). That rejection is general, not RequestInit-only.
- `items: []` inside an accessor literal fails PTS1001 whether or not the getter reads `this.items` (`poison-control.pts`, `poison-this.pts`). `literalType` returns the literal's own type when it has accessors (`objects.go:757`). Not the `checkExpressionCached` poison, and not RequestInit.

## Follow-up in this commit (not acceptance)

`objectCast` copies a RequestInit before the exact and optional interface casts, so a getter whose result is already the field's type is snapshotted in Node's order (body, headers, method, redirect, signal), including on a class. The same copy is what a getter plus an extra field takes, so that case is no longer the relaxed cast that names an `objectN`.

Header properties are copied by `pts_headers_from_object`, which walks the object's own descriptor order and calls getters there. A present `undefined` is still the header `"undefined"`; an absent optional is still skipped. Response headers use that same walk.

A property written in a spread (`{ ...o, headers: { "x-n": "1" } }`) is lowered as the field's own object when the context would otherwise make it a record. The outer value is then the RequestInit copy.

`request_init_shape.pts` locks exact and class-exact getter annotations, variable header case order, impure header getters, a Response with that variable, a getter plus an extra field, and the spread. Parent replay of the review probes matches Node on those four findings. `order.mts` also has a spread plus an accessor in the same literal; that stays the general PTS1001 at `objects.go` and is not a finding. Derived `body: null` is still PTS `""` and Node `"keep"`.

Focused run of `TestRun/request_init` and `TestErrors/request_init` passed, as did `interface_getter_only`, `accessors`, `accessors_integers`, `object_functions`, `iterator_result_getters_inferred`, `spread_copies_keep_order`, `spread_literals`, `object_literal_accessor_shapes` and `records`. `go test ./pts/lower/ ./internal/checker/` passed. This is not the four-job suite. The suite on `8e7e9b3e4` does not include `9caaaa408` or this follow-up and does not accept H16. **CI: pending**, not polled.

This does not accept H14, H14c, H14c2 or H09. Do not pop the H14 stashes. Do not tick H09b5c.
