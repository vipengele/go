---
name: update-backup-guard-is-consulted-in-three-places
kind: invariant
description: update.Config.BackupGuard is asked by removeStaleBackup, by Apply before any request, and by Install right before its first rename; the stale-backup hook is protected only if the consumer passes the same guarded Config.
anchors:
  - path: source/update/stale.go
    blob: "475319448415"
  - path: source/update/apply.go
    blob: d8e9d646d63e
  - path: source/update/install.go
    blob: c358d0099539
  - path: source/daemon/daemoncmd/update.go
    blob: 4dcb4326ebaf
confidence: verified
---

`removeStaleBackup` keeps the backup when the guard says in use or errors (`source/update/stale.go:51`). `Config.Apply` asks via `checkBackupGuard` (`apply.go:140`) before any download, so a refusal makes no request; `Install` asks again before renaming (`install.go:127`), failing closed with `ErrBackupInUse` or the wrapped guard error (`:156-167`). The daemon sets `ucfg.BackupGuard = cfg.Machine` (`source/daemon/daemoncmd/update.go:109`) and `Machine.Apply` sets its own guard on its copy (`selfupdate/apply.go:121`). `daemoncmd/update.go:80-83` documents that the Windows stale-backup hook is protected only when `UpdateCheckHooks` gets that same guarded Config; nothing enforces it. See [[remove-stale-backup-only-on-windows-from-the-hook]].
