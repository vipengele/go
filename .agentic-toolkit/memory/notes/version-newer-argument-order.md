---
name: version-newer-argument-order
kind: gotcha
description: version.Newer(current, latest) is true when its second argument is the newer one; a non-release latest is never newer and a non-release current makes every release newer.
anchors:
  - path: source/cli/spec/version/version.go
    blob: d4929cd21b43
  - path: source/update/downgrade.go
    blob: 420693f4e80c
  - path: source/update/background.go
    blob: 859843925e7e
confidence: verified
---

`Newer(current, latest string) bool` (`source/cli/spec/version/version.go:21`) asks whether `latest` sorts above `current`, so the argument order is easy to invert in a guard:

- `if !IsRelease(latest) { return false }` (`version.go:22`): `Newer(x, "")` is false, so an empty watermark never suppresses a notice.
- `if !IsRelease(current) { return true }` (`version.go:25`): `Newer("", tag)` is true, a dev build is older than every release. A guard comparing a possibly non-release value must filter it through `IsRelease` first; `downgradeFloor` in `source/update/downgrade.go` does.
- "Refuse a tag below a floor" is `Newer(tag, floor)` (`CheckDowngrade`, `downgrade.go`), and "skip a candidate below the watermark" is `Newer(candidate, watermark)` (`Notice`, `source/update/background.go`).

An inverted call compiles and silently gives the opposite answer.
