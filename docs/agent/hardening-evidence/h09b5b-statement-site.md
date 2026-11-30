# H09b5b statement-site cut (C380, D-233) — not acceptance

2026-11-30. Grok-4.7 reviewed the original H09b5b wording and returned NOT READY. This is not a provider refusal. H09b5b stays unchecked.

## Defect

`usedSite` marked the rest of one statement as a by-name call's code, with a raw site key shared by every instance of the method. `Weird<Dog[]>.animals` fails D-094 (`Dog[]` returned as `Animal[]`) in the same comma statement as `maker.make(5)`. The class body is lowered after the trial, so the report stands. The shared site then dropped `maker.make(5)` from `Weird<number>` as well.

The reviewer's same-statement program, before the fix: PTS prints `own TypeError Expected Box<number>, got Box<any>` (and never `made 6`). Node prints `made 6` / `own 0`. The same call in the previous statement already kept `made 6` and `own 0`. The parent ran both.

## Fix

A `usedSite` cut carries `siteOwner(l.subst)` (`substitutionIdentity`; empty only when `subst` is nil). `leavesOutSite` honours the raw cut first, then that owner. The owner-specific pairing is recorded in `containing` so its level cap is this occurrence's. `sitePairing` stays the raw key. `blamingSite` is unchanged, so a failure inside the call is still a cut for every instance.

`run/generic_fallback_keeps_own_call_beside_failed_body.pts` was RED on the missing `made 6` / `own 0`, then GREEN: `named 6`, `made 6`, `own 0`, `erased 1`, `use TypeError Expected Box<Dog[]>, got Box<any>`. The last line is C248 (H17), `// no-diff` against Node's `dogs 1`. The seed is in `needsNarrowing`.

## What this does not claim

C248, C250 (H17) and C251 (deferred H09b5c) are unchanged. A link failure still does not fall back (D-199). emit-c and build agreed on the bad program before the fix; that agreement was not re-probed as a separate post-fix claim. No four-job suite has run on this change. A reviewer of the delta has not returned.
