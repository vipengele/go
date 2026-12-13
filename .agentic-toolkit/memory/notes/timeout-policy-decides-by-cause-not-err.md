---
name: timeout-policy-decides-by-cause-not-err
kind: gotcha
description: resilience timeout compares context.Cause(opCtx) to its own refusal; ctx.Err() is DeadlineExceeded on the system clock but Canceled on a non-system clock.
anchors:
  - path: source/resilience/timeout.go
    blob: d51f6a25d9a3
confidence: verified
---

`timeout.Do` builds the op context with `context.WithTimeoutCause` for the system clock (`source/resilience/timeout.go:109`) and `context.WithCancelCause` plus `clk.AfterFunc` for any other (`:112`), which cannot yield `DeadlineExceeded`. So `opCtx.Err()` differs by clock while `context.Cause(opCtx)` is the per-call refusal on both; `Do` compares the cause by identity (`:81`). A caller's own cancel carries a different cause and is never reported as a timeout. Code that tests `opCtx.Err()` to detect the policy's timeout breaks under `clocktest.Manual`.
