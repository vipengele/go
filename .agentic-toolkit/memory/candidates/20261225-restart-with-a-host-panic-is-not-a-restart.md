---
about: "RestartRequested is also false for an error holding a *host.PanicError; every leaf being a restart is not enough"
saw:
  - source/daemon/restart.go
targets: a-requested-restart-is-never-joined
verdict: still-true
---

`RestartRequested` (source/daemon/restart.go) first refuses an error that holds a `*PanicError` or a
`*host.PanicError`, then asks `onlyRestarts` about the leaves. The joined-error rule of the note is unchanged.
