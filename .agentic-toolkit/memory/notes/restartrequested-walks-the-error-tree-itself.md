---
name: restartrequested-walks-the-error-tree-itself
kind: gotcha
description: daemon.RestartRequested walks Unwrap() []error and Unwrap() error by hand and is false for any tree holding a *PanicError, so it cannot be replaced by errors.Is(err, ErrRestartRequired).
anchors:
  - path: source/daemon/restart.go
    blob: 63e650dd2027
confidence: verified
---

`RestartRequested` is true only when every leaf of a possibly joined error is or wraps `ErrRestartRequired`. `onlyRestarts` (`restart.go:36-60`) recurses through joined and wrapped errors itself, and an empty join has no leaf so it is false. Any `*PanicError` in the tree makes the result false (`restart.go:29-32`), even one wrapping a restart. `errors.Is` would be true for a join that also holds a non-restart error such as a stop timeout, which would turn a failed shutdown into a clean exit 0.

The package depends on neither cobra nor cli/core, so the function only reports; the consumer's run function returns nil to exit 0 (`restart.go:10-17`).
