# H19a reproducer (C40)

2026-12-20. The named `reproducer` ran in worktree `.claude/worktrees/agent-a80add08621123d0c` on `2b7850821c` (before the fix). Its `pts/third_party` gitlinks were empty; it symlinked `bdwgc`, `libuv`, `mbedtls`, `pcre2`, `ryu` and `libbacktrace` to main. Those typechanges stay in the worktree and are not part of the slice.

## What it showed

String-result `+` and `+=` on that compiler call `toString` for `any`, a union and an interface. Node calls `valueOf` first. Nothing crashed, hung, or reported PTS1001.

Its `pts/tests/run/concat_valueof_dynamic.pts` (30 expect lines, Node matches the block, no `// skip:`) failed `TestRun` on that tree: pts printed `sT` / `Ts` / `uT` / `Tx` / `hT` / `sT` / `qST` / `iC` / `fF` / `lL` / `str t` and ran `toString` on the left operand before the right operand was evaluated (`left t5 right`). The guards already matched: a class operand, `+=` onto `string | number`, only `toString`, `valueOf(): string` on the class, an inherited method, a non-primitive `valueOf` on the class, `any + any`, and `null` or a string member.

`(V | null) + 1` and `(string | V) + 1` do not compile (TS2365, TS18047). Not PTS1001. Not in the run test.

Two rows are the same bug outside `any` / union / interface, and the reproducer left them out of its expect block: an object literal's own type (`"l" + lit` is `lL`, Node `l4`) and a class whose `valueOf` is a function field (`"f" + new FieldValue()` is `fF`, Node `f9`). The slice's test covers both. `litAny + 1` and `fieldAny + 1` already matched on the old compiler, so the runtime calls those `valueOf`s once the operand goes through `pts_value_add`.

## Review 1, after the fix

The reviewer's one defect: `needsToPrimitive` scanned `t.Fields` and missed an inherited function field (`"s" + new FieldChild()` was `sP`, Node `s3`; the same for `+=` and a grandchild). Not a regression (a HEAD overlay of `lower.go` printed the same). The predicate now uses `Class.Field`, which walks parents. `run/concat_valueof_dynamic.pts` gained `s+fieldOwn`, `s+fieldChild`, `fieldChild+s`, `+=fieldChild`, `s+grand` and `s+fieldUnion`, and the generator's fixed lines include `FieldChild`. Parent: Node prints `c3` / `s3` / `3s` / `s3` / `g3` / `u3 3s`, and `TestRun` plus `TestRunMatchesNode` for that file pass.

A getter `valueOf` is not this predicate. Parent replay of `/tmp/h19a-fix/getter.pts`: Node `g7`, `g4`, `5 number`, `8 number`; pts `gG`, `gC`, `C1 string`, `G1 string`. `any + 1` already took `pts_value_add` before this slice. Recorded as C438, open for H29.

A missing string element lowers as `ir.Value` though tsc says `string`. Treating every `ir.Value` as `any` made `s[3] + "!"` a dynamic add and changed two IR goldens. `operandNeedsToPrimitive` asks the checker's type in that case, so a string element stays on ToString (the golden is unchanged) while `any` and `never` (held as a value) take the default hint. `TestStringElementKeepsUndefinedWhereAnyValueFits` passes as it stood. `TestCodeThatTscNarrowsToNoValueIsATrapWhereTheNarrowingCantBeStale` now expects `string(+(box("unexpected "), x))`, because `never` is a value and the test's point is the trap, not the hint. The whole `pts/lower` package then passed.

The resumed reviewer (delta only) returned READY. It rebuilt and diffed `concat_valueof_dynamic.pts` against Node (empty, including `c3` / `s3` / `3s` / `s3` / `g3` / `u3 3s`) and ran a parent-walk probe: a grandchild with its own field (`e3`), a mid class (`m5`), `+=` and `string | Great`, a shape method, a shape function field, a spread of `FieldParent` (`r7`), a generic class field (`b4` / `c6`) and a redeclared function field (`s8`; HEAD had been `sQ`). A non-function shadow does not compile (TS2416).

One miss it reported is not this change: a function field `valueOf` on a subclass of a method still prints `s2` where Node prints `s8`, and a HEAD overlay of `lower.go` prints `s2` too. Parent replay of `/tmp/h19a-fix/shadow.pts`: Node `s8` / `s2` / `s8 9 number`; pts `s2` / `s2` / `s2 3 number`. `call_conversion_method` finds the inherited `PTS_METHOD` and never reads the field. `any` already took that path. Recorded as C439, open for H29.
