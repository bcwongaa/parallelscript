# H16 review 11: ready

Delta review of `5ab40b745` (the review-10 follow-up) by a fresh `reviewer` subagent (claude-opus-5-5), 2026-12-09. Its report follows verbatim, apart from this header. Probe archive: `h16-review11-probes.tar.gz` (656 entries, `h16-review11/MANIFEST.txt`, `replay.sh`; checked by the parent: no private keys, no binaries). The parent's disposition follows the report.

The required four-job suite on `5ab40b745` (snapshot `/tmp/h16-snap6`) passed: exit 0, **7,000 pass / 417 skip / 0 fail**, ten packages PASS, corpus **264 / 36**, empty stderr, 58,434 snapshot files unchanged through the run.

## Report

READY

5ab40b745 fixes review 10's F1 (C393) and F3 (C395). I replayed all 89 probes from review 10 on n11. 85 give the same output as the recorded n10 runs. The other 4 are exactly the F1 lines, and n11 now prints what Node prints there:
- `a03` `headers-number-value 9`
- `a05` `9`
- `a07` `mixed 1 2 3`
- `a10` `values a=1 b=true …` and `resp 201 0 3`

`f01` still matches its expect file. `Response.json` costs what it cost at a302033b4 again. ASan/UBSan, TSan and the publication checker are clean. I found no silent wrong value on a common path. The findings below are all Low.

Tags: n11 = 5ab40b745 (`/tmp/h16-snap6`), n10 = 91ae9eb4b, n9 = a302033b4, pre = before H16. Probes are under `/tmp/h16-review11/p/`. I didn't touch the repo checkout (still clean) or `/tmp/h16-snap6`.

## Findings

### F1 (Low; new in 5ab40b745): a function value in a header record now ends the process, and `try/catch` can't stop it
- **Where:** `header_set_value` (`pts/runtime/src/map.c:401-406`) calls `pts_value_to_string` on every value. For a function, that function calls `pts_panic` (`string.c:411`), which runs `exit(1)`.
- **Probes:** `p/v/v02-function-value.pts` (`any` record `{a:"x", f:(n)=>n+1}`), `v03-function-undeclared.pts` (an undeclared `headers` member with `cb: () => 1`), `v04-method-literal.pts` (`any` literal with a method `m(){…}`).

| run | output |
|---|---|
| Node | `got x "(n)=>n + 1"` then `after` (v04: a catchable TypeError, because of the multi-line source) |
| n11 | stderr `Uncaught TypeError: converting a function to a string is not supported yet`, exit 1; neither `catch` nor `after` runs |
| n10 | `got x null` then `after` (the value was dropped) |

- **Why only Low:** SPEC:301 already lists "converting a function to a string" as not yet supported, and the failure is loud. Still, a program that ran to the end on n10 now dies with no way to catch it.
- **Suggested fix:** throw a catchable TypeError in the walk, or skip function values and record that as a divergence. No test covers this case.

### F2 (Low; the `any` path behaves this way since pre, the mismatch between paths is new in 5ab40b745): non-string header values convert on some paths and throw on others
- **Narrow path:** a narrow interface that hides `headers: {"x-a": 1}` now gives `"1"`, as Node does.
- **`any` path:** the same object passed as an `any` init throws D-070's TypeError. This affects `Response.json`, `new Response` and `new Request` (`p/j/j12-any-init-headers.pts`).
  - Node prints `json-nums 1`, `resp-nums 1`, `req-nums 1`.
  - n11 and n10 print `… threw TypeError Expected {headers?: Headers | Record<string, string> | …; status?: …}, got Object`.
- **Hash-map objects:** JSON data and `Record<string, number>` / `Record<string, any>` throw the same TypeError in every version, pre included (`p/v/v11-hashmap-values.pts`). Example: `new Headers(JSON.parse('{"content-length": 0}'))` is `content-length="0"` in Node and a TypeError in n11.
- **Same object, different results:** `new Headers(anyProgramObject)` converts, but `new Request(url, anyInit)` throws when `anyInit.headers` is that same object.
- **Docs claim more than holds:** D-239's reason says the two paths "should agree". SPEC says "the values of a header record become strings as Node converts them". Neither is true for `any` inits or hash-map objects. Fix the docs or extend the conversion.
- **Related (pre included):** a declared `headers?: any` member is refused at compile time with PTS1001 "RequestInit's `headers` does not accept `value`" (`p/j/j13-any-member-headers.pts`).

### F3 (Low; new in 5ab40b745): two contrived cases where n10 happened to match Node and n11 doesn't
- **Library objects as a header record through `any`** (`p/v/v08-lib-objects.pts`):
  - `new Headers(new AbortController() as any)`: Node gives an empty set and so did n10; n11 gives `signal="[object Object]"`.
  - Request and Response: Node gives an empty set; n10 gave their string fields; n11 adds `headers="[object Object]"`, `status="200"` and so on.
  - Header values that are library objects: Node prints `[object Headers]` and `[object AbortController]`, n11 prints `[object Object]`.
- **`declare x: number` field** (`p/v/v09-class-field-forms.pts`): Node `declare s="a"`, n10 the same, n11 `declare s="a" x="0"`.
- **`x!: number` field:** Node `x="undefined"`, n11 `x="0"`.
- Both field cases come from the existing object model: `JSON.stringify(new Declared())` is `{"x":0,"s":"a"}` in every version (`v11`). The walk just inherits it now.

### F4 (Low; since pre, not recorded): header values with characters above 0xFF are accepted
- **Probe:** `v01` `nonlatin1`.
- **Node:** `TypeError Cannot convert argument to a ByteString because the character at index 0 has a value of 8364 which is greater than 255.`
- **n11, n10 and pre:** all accept `a="€"`.
- **Not recorded:** I found nothing in docs/ apart from statusText (review 9). The parent's note "as Node's ByteString conversion runs it" holds for the ToString step only, not for the range check.

### F5 (Low; test quality): one new behaviour isn't locked by the new test
- **The new test's expect block** is exactly Node 24's output: I ran Node on `p/t/fetch_init_undeclared_header_values.mts` and diffed.
- **Mutants:** I applied each patch in `mut/m*.patch` to a copy of the runtime and ran the new test against it.
  - m2 (object fields skipped): caught.
  - m3 (numbers, booleans and sized integers skipped): caught.
  - m1 (setter-only property skipped instead of giving `"undefined"`): not caught. The mutant does change behaviour: `v07` loses `s="undefined"`.
- **Also not tested:**
  - typed string-field paths whose run-time object has extra non-string fields (`v05` `iface-extra`, `subclass`, `union-extra`; changed and now equal to Node);
  - the order of getters and `toString` calls, and a throwing `toString` (`v07`);
  - function values (F1).
- **Second new test:** it documents the intentional D-239 difference clearly. Node prints `method-number 5` / `body-number POST` / `status-string 201`, the test expects TypeErrors, and its header comment says so.

## Performance (verified, callgrind, `PTS_THREADS=1`)
- **`Response.json`** (`perf01`): n11 277,797,564 instructions vs n9 277,863,436, so it is back to a302033b4's cost (n10 was 491.9M).
- **Constructor** (`perf03`): n11 209,211,786, unchanged.
- **String-only walk** (`perf04`, 20,000 iterations × three paths × 5 string fields: `new Headers(anyRecord)`, a typed field object, a hidden member):
  - n11 1,139.4M vs n10 1,128.9M, which is +0.93%.
  - `pts_headers_from_object` inclusive goes from 245.3M to 253.6M, about 28 instructions more per string field (the `pts_value_to_string` call).
  - That is too small to see in wall time.
  - A cheaper win already exists before this commit: the walk calls `pts_is_error` once per field, costing 56 instructions per field (16.8M). Calling it once per object, plus a direct `PTS_FIELD_STRING` case, would more than pay back the new cost.

## What held
- **Conversion matches Node** (`v01`, `v05`, `v06`, `v07`, `v10`, `v12`): numbers including -0, NaN, ±Infinity, 1e21, 1e-7 and 2^53+2; booleans; null and present undefined; nested objects; arrays and holes; `toString` then `valueOf` order; `toString` returning an object; neither returning a primitive (TypeError); a throwing `toString` stops the later reads; RegExp; Map and Set; typed arrays; Date; Error values (`Error: m`); class instances with and without `toString`; 100,000-character strings; Latin-1 text.
- **PTS types (no Node run):** i8 to u64, f32, f32 NaN and an `int` beyond 2^53 all print exactly.
- **Accessors:** an object literal's getters run once, in order; setter-only reads `"undefined"`; getter+setter works. Class getters and setters, private `#` fields and static fields are skipped, as in Node.
- **Absent vs present:** an absent optional is skipped, a present undefined is the header `"undefined"`, an optional class field gives `"undefined"`, and a parameter property is included.
- **Sources:** element reads, `find`, record entries and `Map.get`.
- **Errors** (`v13`): inherited name and message are still skipped, and nothing internal to the error layout leaks. Node throws because of `stack` (C401, recorded).
- **`Response.json`** (`j11`, `j01`, `j02b`):
  - init members are still read once, in Node's order;
  - header values are converted before data's `toJSON` (`log: y.toString,toJSON`, as in Node);
  - the status RangeError comes before the header-value TypeError;
  - `content-type` is added only when absent, in any capitalization and from a Headers object or pairs;
  - a number `content-type` counts as present (`content-type=true` via a hidden member);
  - `Response.json(null)` gives the body `"null"`, a null-body constructor adds no text/plain, and `text()` and `json()` match;
  - j01 and j02b on n11 equal n10 and n9 apart from the known library message gaps (C398).
- **`#body`** is written only by the constructor and `json`, and as a private field programs can't see the extra write. `pts_publish()` comes after the last store and before return, the same pattern as `path.pts:477`. The publication checker is clean on a `Response.json` loop and on `c11`.
- **Threads and GC:** bdwgc scans stacks conservatively, so `record` and `obj` in C locals stay reachable while `toString` allocates. The record isn't visible to the program until it is published.
  - `c11` calls `toString` and getters in the walk from 64 `.par` callbacks and from `parallel` tasks: output correct, TSan clean.
  - `f11` runs a reusePort server answering `Response.json` with a narrow init that hides number and object headers, against `fetch` with a narrow init: matches its expect file.
  - ASan/UBSan (with `-fno-sanitize=function`, because of the already-recorded C397) is clean on `v01`, `v07`, `c11` and the new test, with the same output as the plain builds.

## Archive
`/tmp/h16-review11/h16-review11-probes.tar.gz`: 656 entries (624 files), with `h16-review11/MANIFEST.txt` and `replay.sh`. It holds no private keys and no binaries.

## Parent disposition (2026-12-09)

H16 is accepted at `5ab40b745`: this READY verdict and the four-job suite above are on that exact commit. The findings are Low. Each is dispositioned below. The code items are a follow-up commit after acceptance, which the next slice's suite and review cover.

- **F1 → C402, follow-up.** A function value in a header record becomes a catchable TypeError, not an exit. Node gives the function's source text, which ParallelScript doesn't keep, so the TypeError is an intentional difference.
- **F2 → C403, H29; docs corrected in the acceptance commit.** An `any` init whose `headers` holds non-string values, and a hash-map object of non-strings, still throw D-070's TypeError where Node converts. This predates H16. D-239's "should agree" was about members of another type, which do agree (`any` and a narrow type both throw). SPEC's sentence now says that program objects convert and that hash-map objects and `any` inits don't yet.
- **F3 → C385 and D-141.** A library object walked as headers is C385's class (H29); its object fields now show as `[object Object]`. `declare x: number` and `x!: number` reading 0 is D-141's zero value, which `JSON.stringify` already shows. Both are noted on C385's row.
- **F4 → C398 (H29).** A header value with a character above 0xFF is accepted where Node throws (ByteString). This predates H16 and is added to C398's list.
- **F5 → follow-up.** The run test gains the setter-only property, a typed string-field object with extra non-string fields (`v05`), and a throwing `toString` that stops the walk. The function value's TypeError goes in the intentional-difference test.
- **Performance → follow-up.** The walk checks `pts_is_error` once per object and stores a string field without the ToString call, as the reviewer suggests.
