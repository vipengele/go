---
name: a-requested-restart-is-never-joined
kind: gotcha
description: daemon.RestartRequested is false once any leaf of a joined error is not a restart, so the update guard and Machine.Apply log side errors at Warn instead of joining them into the restart error.
anchors:
  - path: source/daemon/restart.go
    blob: 63e650dd2027
  - path: source/daemon/update_guard.go
    blob: c88641c65df0
  - path: source/daemon/selfupdate/apply.go
    blob: 32443b8917c6
confidence: verified
---

`RestartRequested` is true only when every leaf is or wraps `ErrRestartRequired` (`source/daemon/restart.go:34`, `onlyRestarts`); an `errors.Join` with anything else is a failure, so the process would exit non-zero and a supervised restart would read as a crash. Hence `bootUpdate` logs the store error of a rolled-back Boot at Warn (`source/daemon/update_guard.go:51`) and returns a bare wrap of `ErrRestartRequired` (`:53`), and `Machine.Apply` logs a failed post-update hook and the not-supervised warning (`selfupdate/apply.go:146-151`) and returns a result wrapping only `ErrRestartRequired` (`:156`). See [[restartrequested-walks-the-error-tree-itself]].
