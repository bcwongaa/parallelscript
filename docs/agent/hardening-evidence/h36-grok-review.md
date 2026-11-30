# H36 grok review — accepted (D-234)

2026-11-30. Grok-4.7 reviewed the original H36 wording and returned READY. This is not a provider refusal. The 2026-10-26 gpt content flag stays recorded in `h36-port-review.md` and is not a verdict.

## Parent replay

`pts-bin/pts build --target aarch64-macos pts/tests/run/hello.pts` exited 1 and wrote no binary. Clang was invoked as `clang --target=arm64-apple-macos11` and failed in the host glibc headers. The tool then printed `cross-compiling for aarch64-macos needs a Mac with Apple's command line tools`.

`TestMacOSTargetPropagatesToEveryBuildStep` and `TestMacOSAndLinuxUseSeparateArchivesWithTheSameCompiler` passed. `TestMacOSBuildsNameTheOldestMacOSTheyRunOn` skipped (`needs macOS`). `TestMemoryUsageKeepsHeapCountersFromOneSnapshot` passed (0.54s). `TestMacOSHandoffBeforeListenerStartup` startup and stopped passed. Those two are Linux surrogates, not a native Mac run.

## Suite

No code changed for this acceptance. The required four-job suite on `ea1f0f6a1` (the code parent of the H09b5b docs commit) was **6,633 pass / 407 skip / 0 fail**, ten packages PASS, corpus 264 / 36. **CI: pending**, not polled. The historical Mac suite (scratch `35089901e`, run 40286550840) is not certification of this SHA.

## Left open

C367 stays H14 (`run/macos_fetch_burst.pts` stays skipped). Keychain certificates are not trusted (SPEC §2.2). Intel Macs stay out of scope. H09b5 and H09 stay open.
