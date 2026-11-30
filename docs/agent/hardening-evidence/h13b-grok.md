# H13b grok reproduction and review — accepted (D-235)

2026-11-30. Grok-4.7 executed the original H13b wording. This is not a provider refusal. The 2026-10-26 gpt content flag stays recorded in `h13b.md` and is not a verdict. The inspection notes in that file were not the RED.

## RED

`TestHTTPChunkAndLineFraming` failed 37 leaves before the decoder change, on HTTP, HTTPS and fetch. A chunk-size of `+2` was answered `200` with body `/probe:ab` and the pipelined marker was dispatched. `-2` was `413`, not `400`. `0x2`, a leading space, trailing junk and an empty size line were accepted. `NotAField` and `Foo : bar` were accepted as trailers. A last chunk with no blank line consumed the following `GET /marker` as trailers. Fetch printed `ok 200 "ab"` for `+2`, `2 junk` and `NotAField`. `POST /probe\rX HTTP/1.1` dispatched the CR inside the target.

The named controls already passed on that tree: a normal chunked body, `2;ext=1`, `2;ext="a;b"`, `2 ; ext=1`, `X-Trace: 1`, leading zeros, uppercase hex, LF-only chunk lines, a chunk terminator that is not LF, and a bare CR in a header value.

## Fix

`pts_http_dechunk` no longer calls `strtoull`. The size is `1*HEXDIG` on that line only. `chunk-ext` is `*( BWS ";" BWS token [ BWS "=" BWS (token / quoted-string) ] )`. A trailer line must be a field-line. An unfinished line still returns 0 until 1024 bytes without a newline. A size above 64 MiB is still `-2` (413). A bare CR in the request line is rejected. The test also allows replacing that CR with SP; this slice rejects it.

## Review and suite

The named reviewer returned READY. One false comment, that `is_token_char` still treats `=` as a token, was removed before the suite. `=` is already excluded there. The parent reran `TestHTTPChunkAndLineFraming` (64 leaf passes), `TestHTTPFramingRejectsAmbiguityAndKeepsValidBoundaries`, `TestHTTPServer`, `TestFetchFromGoServer` and `TestHTTPSServer/the_protocol_inside_TLS`.

Required four-job suite, after that comment fix and before these docs: **6,701 pass / 407 skip / 0 fail**, ten packages PASS, corpus 264 / 36. **CI: pending**, not polled.

## Left open

H14b1, H14b2, H14b3 and H09 stay open. H13a is unchanged. No proxy exploit is claimed.
