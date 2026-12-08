# H16 review 8: interrupted, findings reconstructed

Review of `390086b52` (the review-7 follow-up) by a `reviewer` subagent (claude-opus-5-5), 2026-12-08, 21:14–21:38. The session was cut off before the reviewer reported, and the four-job suite it ran beside it was cut off before `pts/tests` finished (4,538 pass / 69 skip / 0 fail when it stopped). No verdict exists. On 2026-12-09 the parent rebuilt the findings below from the reviewer's transcript (`d48db720…/subagents/agent-a2db58c654037010e.jsonl`, its own notes) and its probe directory, and re-ran each one on HEAD. Probe archive: `h16-review8-probes.tar.gz` (3,751 members, `r8/MANIFEST.txt`; the reviewer's `r8/` directory: `acc/`, `calls/`, `dyn/`, `lib/`, its replays of rounds 1–7, `run8.sh`, `cmp8.sh`, `show8.sh`; the parent added `.n9` outputs of the follow-up; no private key).

Tags in the probe outputs: `n8` = `390086b52` (`/tmp/h16-snap3`), `n7` = `745b645b2`, `r6` = `8b025195d`, `base` = `ab9ee1ec1`, `pre` = `9f3382b8c7` (before H16), `node` = Node 24, `n9` = the follow-up.

## Suite on `390086b52`

Re-run 2026-12-09 on the snapshot `/tmp/h16-snap3` (rebuilt with `make build`): exit 0, **6,995 pass / 413 skip / 0 fail**, ten packages PASS, corpus **264 / 36**, empty stderr, 58,411 snapshot files hashed before and after, unchanged. This baseline does not accept H16.

## Findings (reconstructed)

### 1. A relaxed cast to RequestInit or ResponseInit fails when another object of the value's type has a getter (regression of `390086b52`)

`390086b52` stopped copying a RequestInit or ResponseInit at every conversion (review 7, finding 1). A value that holds the dictionary became the object itself, through a relaxed cast (D-066). `accessorProvides` copied it only when tsc's type of the value declares a field by an accessor. The relaxed cast's check runs after lowering over the whole program. It fails when any object that may reach the value's type holds the field by a getter, and names that object's type with an `objectN`:

| probe (`acc/`) | n8 | n7, Node |
|---|---|---|
| `b01`: a getter literal through `const view: { method: string; note: string }`, then `const ri: RequestInit = view` | PTS1001 `… when it may refer to a {get method: (object4) => string; note: string} …` | `b01 PUT1 PUT2 2` |
| `b14`: `send(plainOpts)` with `plainOpts: Opts`; a getter literal of type `Opts` elsewhere in the program | PTS1001 (also on `pre`) | `plain PUT`, `getter-read POST` |
| `b02`, `b07`, `b10`, `b12`, `b13`: the same through a ResponseInit view, a parameter, a class getter's view, a `view[]` element and a ResponseInit parameter | PTS1001 | Node's lines |

`b04`, `b09`, `b11` and `b15` (setter only, the view given straight to `new Request`, a view with no getter, the poison control) matched Node on n8.

### 2. `Response.json` read its dictionary's `headers` twice

`calls/a02`: `Response.json(1, rexact)` with `rexact: ResponseInit` of exact getters.

- **n8:** `res-json headers status statusText headers 201 st3 r`.
- **Node:** `res-json headers status statusText 201 st3 r`.

`Response.json` built `new Response(body, init)`, which reads each member once, and then read `init.headers` again for its content type check.

### Leads the reviewer closed itself

- **`calls/a01`:** `new (Request)(…)` is PTS1001 on every CLI. Not H16.
- **Exact-getter RequestInit (`calls/a02` `new`, `lib/d01`):** the getters run where the literal becomes RequestInit, before the probe resets its log. That is C384 (intentional).
- **`lib/d02` `json-class`:** n8 gives `application/json` where Node gives `text/x`. The parent re-ran it with the log printed at the declaration (`/tmp/h16r9/p/classcopy.pts`): the copy reads each getter once, at the declaration. In `d02` the log already held three entries there, so the getter returned `{}`. That is C384's copy-at-declaration timing, not a double read.
- **Match Node on n8:** signals with a bodiless input (`lib/d05`), `fetch` call forms (`calls/a03`), and a user union shaped like HeadersInit holding a class (`dyn/e02`).
- **C384:**
  - `lib/d03` (copy trace);
  - `calls/a04`: a user `fetch` and `Request` that shadow the library's, given `{ method, body: string | null }`. That body isn't the dictionary's representation, so the value is copied where it converts. n7, r6 and base print the same.
- **D-070, same on n7, r6 and base (`dyn/e01`):** an `any` record with a number or object value given as headers is a TypeError at the checked boundary. Node stringifies it (`a,n=1,2`).
- **Not H16:** `lib/d04` builds a second `Request` from a consumed body, which this Request allows and Node refuses, so its lines differ (`d05` is the same probe without a body). `Response.redirect` and `Response.error` are missing. Both belong to the http library.

## Parent disposition (2026-12-09)

### Finding 1: confirmed, fixed

RED: `run/fetch_init_relaxed_getters.pts` on `390086b52` gives four PTS1001s naming `object4`–`object7` (lines 13, 22, 24, 29). Node 24 prints the expected lines.

The fix decides after lowering, where the check is:

- A relaxed cast to RequestInit or ResponseInit also builds its copy (`fetchInitFallback`), quietly. A copy that reports anything counts as no copy. Any relaxed casts made while building the copy are held back with it.
- A new step before the dynamic types are prepared (`copyUnheldFetchInits`) runs the relaxed check (`failsRelaxedCast`) on those casts alone. Where the check would fail, the cast takes its copy: the `ClassCast`'s operand becomes the copy-shape object, and the copy's held-back casts join the list.
- A cast the code no longer holds (a dropped trial's function, or a replaced node) keeps the old report.
- `checkRelaxedCasts` then recomputes the sources and checks everything that remains.

A value whose relaxed cast passes stays the object itself (review 7's identity, callee-change and frozen lines still pass). One whose type another getter object reaches holds a copy made where it converts. That is C384's recorded class, now also reached through the program-wide check.

### Finding 2: confirmed, fixed

RED: on `390086b52` the `json` line logs `headers status statusText headers`; Node logs `headers status statusText`.

`Response.json` now reads `headers`, `status` and `statusText` once, in Node's order. It serializes `data` after those reads, then hands the constructor a fresh dictionary and `"application/json"` as the body's default content type, through a new last constructor parameter, `bodyType`. Data with no JSON text (`undefined`, a function, a symbol) is now `TypeError: Value is not JSON serializable`, after the reads, as in Node. Before, it gave an empty body with `application/json`. The local is typed `string | undefined`: PTS checks `JSON.stringify`'s declared `string` at the binding.

GREEN: `run/fetch_init_relaxed_getters.pts` (7 lines) matches Node 24 line for line.
