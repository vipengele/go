---
name: installed-discard-deletes-the-backup-machine-needs
kind: gotcha
description: update.Installed.Discard removes the backup unconditionally, which is the file Machine.Confirm removes and rollback restores, so after Machine.Begin a daemon must not Discard.
anchors:
  - path: source/update/install.go
    blob: c358d0099539
  - path: source/daemon/selfupdate/machine.go
    blob: 7dc09d9f50c0
  - path: source/daemon/selfupdate/apply.go
    blob: 32443b8917c6
confidence: verified
---

`Installed.Discard` removes `i.backup` (`install.go:233-238`). After `Machine.Begin` records the update
pending, that same file is what `Machine.Confirm` later removes (`machine.go:240`) and a rollback
restores, so a caller that discards the backup after Apply leaves a pending record with nothing to roll
back to. `Machine.apply` keeps the backup on purpose (`apply.go:101-102` doc, and returns it in the
restart error at `:155-156`).

A Runner whose `Err` wraps `ErrRestartRequired` is not `ErrRunnerExited`: the supervisor returns
`ErrRunnerExited` only for a nil `Err` and wraps a non-nil one with `l.wrap` (`supervisor.go:605-608`).
Restart detection is in [[a-requested-restart-is-never-joined]].
