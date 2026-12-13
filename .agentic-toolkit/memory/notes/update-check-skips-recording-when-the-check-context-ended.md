---
name: update-check-skips-recording-when-the-check-context-ended
kind: gotcha
description: afterAttempt records nothing when the check's own ctx ended, because the error alone cannot distinguish a command-end deadline from a per-request timeout; staticcheck QF1008 also forces r.EnvVar rather than r.Identity.EnvVar.
anchors:
  - path: source/update/check.go
    blob: f29fe1be2cbc
  - path: source/update/errors.go
    blob: b12ffb39c270
confidence: verified
---

`afterAttempt` (`check.go:146-148`) returns `(st, false)` when `ctx.Err() != nil` or the error is `context.Canceled`, so an attempt cut short by the command ending does not throttle the next check. It must read the context: `classifyError` turns any deadline into `*TimeoutError`, so the error cannot tell the command ending from the source's own request timeout. A failed attempt keeps `LatestVersion` when it was learnt on the same channel and clears it otherwise (`check.go:151-156`).

`Config` embeds `spec.Identity`, and staticcheck QF1008 rejects `r.Identity.EnvVar`, so call `r.EnvVar`.
