---
name: update-managed-notice-check-is-abandoned-at-the-context
kind: gotcha
description: The background update check runs CheckManaged on its own goroutine bounded by the check's context, because CheckManaged takes no context; a cut-off check keeps the default notice text.
anchors:
  - path: source/update/background.go
    blob: 859843925e7e
  - path: source/update/background_test.go
    blob: 6ad2ec20d952
confidence: verified
---

After `runCheck`, the check runs the managed-install probe only when a release would be announced (`k.announces(higher(k.saved, k.result))`, `source/update/background.go:93`) and stores its `Instead` for `Notice` (`:94`). `CheckManaged` takes no context (Executable, EvalSymlinks, container probe, caller Detectors), so `managedInsteadWithin` (`background.go:184`) runs `managedInstead` on its own goroutine into a one-slot channel (`:189`) and selects against the check's context. A context already done skips it; a probe still running when the context ends is abandoned. Without the bound, `Finish` would wait on `done` with no limit. Consequence: when the network check is cut off at CheckWait, a managed install (e.g. a container) can still print the default "Run '<name> update'" notice for a release already in saved state. `TestFinishDoesNotWaitForABlockedManagedCheck` (`background_test.go`) pins the bound.
