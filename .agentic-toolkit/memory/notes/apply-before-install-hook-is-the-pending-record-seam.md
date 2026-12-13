---
name: apply-before-install-hook-is-the-pending-record-seam
kind: rationale
description: A daemon self-update records pending from a BeforeInstall hook, because Preflight hooks must be side-effect free and a hand-composed Apply never raises HighestApplied.
anchors:
  - path: source/update/apply.go
    blob: d8e9d646d63e
  - path: source/daemon/selfupdate/cycle.go
    blob: 819978f31b61
  - path: docs/adr/0035-apply-runs-a-before-install-hook-so-a-self-update-records-pending-before-the-swap.md
    blob: 86dd7af03900
confidence: verified
---

`BeforeInstall` hooks run in `Config.apply` after `checkStaged` (`source/update/apply.go:159`) and before install, in order, the first error stopping the rest (`:164-166`). A hook error discards the staged binary, renames nothing, skips `recordApplied` and returns `update: before install: %w`. Do not record pending from a `Preflight` hook: ADR-0029 requires those to be side-effect free since a later hook or Install can still refuse. Composing Apply's exported steps by hand is wrong too: `recordApplied` (`apply.go:191`) is unexported, so HighestApplied never rises (ADR-0035). The self-update cycle uses this seam to call `Machine.Begin` (`source/daemon/selfupdate/cycle.go`, `applyWithHook`).
