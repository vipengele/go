---
name: update-check-runs-detached-and-rethrottles-under-the-lock
kind: gotcha
description: The update background check runs on a context detached from the command's, re-throttles after taking the lock, and bounds its wait with a real timer, not the Now seam.
anchors:
  - path: source/update/background.go
    blob: 859843925e7e
  - path: source/update/config.go
    blob: 68da61105f87
  - path: source/update/state.go
    blob: 5a1270cbd846
confidence: verified
---

- `Config.Start` (`source/update/background.go:68`) runs the goroutine on `context.WithCancel(context.WithoutCancel(ctx))` (`:80`), so only `Finish` or the check's own cancel stops it, not the command's context.
- After taking the lock, `runCheck` re-throttles with `throttleElapsed` only (`:119`), not full eligibility, so `Getenv`/`IsTerminal` never run on the goroutine; when another process just checked, the reloaded `LatestVersion` is this run's result with no query and no save.
- `Finish` waits on a real `time.NewTimer(CheckWait)` (`:210`); the `Now` seam only stamps state. The bound holds only while Locker, Source and StateStore honour ctx; `fileStore` I/O runs through `within` (`state.go:99`) and abandons its I/O on ctx end.
- The default `Locker` is `dirLocker` (`config.go:299`, `:326`), which `MkdirAll`s StateDir first because filelock refuses a missing directory.
- What the check does when ctx ended is in [[update-check-skips-recording-when-the-check-context-ended]].
