---
name: update-channel-state-has-two-writers-under-one-lock
kind: invariant
description: update's State is written whole by two writers (runCheck and recordApplied) that must Lock, Load, modify and Save; the downgrade guard fails closed and the record fails open.
anchors:
  - path: source/update/state.go
    blob: 5a1270cbd846
  - path: source/update/check.go
    blob: f29fe1be2cbc
  - path: source/update/background.go
    blob: 859843925e7e
  - path: source/update/apply.go
    blob: d8e9d646d63e
  - path: source/update/downgrade.go
    blob: 420693f4e80c
  - path: source/update/github.go
    blob: f5897b81e3ce
confidence: verified
---

Decisions are in ADR-0027; these are mechanics a change must keep.

- `fileStore.write` (`source/update/state.go:160`) marshals the whole struct, and a missing or corrupt file loads as the zero State with nil error (`:123`). `runCheck` (via `afterAttempt`, `check.go:146`, `background.go:123`) and `recordApplied` (`apply.go:191`) both Lock, Load, modify, Save under the same Locker. A writer saving a State built elsewhere clobbers the other's fields (`LastAttempt`/`LatestVersion` vs `HighestApplied`).
- `CheckDowngrade` (`downgrade.go:22`) returns the Load error, so an unreadable state refuses the install; `recordApplied` ignores lock/load/save failures because the binary is already replaced. A corrupt or deleted file resets the floor (`downgrade.go:20`): the documented limit.
- Guarded twice: `updatecmd.go:191` before the prompt, and `apply.go:135` unless `AllowDowngrade`.
- A failed attempt records its channel; `lastAttemptOn`/`latestVersionOn` (`state.go:40,49`) read another channel's attempt as none, so otherwise an unreachable source would be queried on every run after a channel switch.
- `latestByRedirect` (`github.go:184`) yields only tag and URL (no prerelease flag), so Stable alone uses it; Beta and Edge use `highestListed` (`:309`, `maxListPages` 10 at `:302`).
