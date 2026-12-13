---
name: remove-stale-backup-only-on-windows-from-the-hook
kind: rationale
description: UpdateCheckHooks removes the stale <exe>.old only when the host is Windows, since elsewhere a run between Install and Rollback would delete the backup Rollback needs.
anchors:
  - path: source/update/stale.go
    blob: "475319448415"
  - path: source/update/checkhooks.go
    blob: 09ac2ec6c6ff
  - path: source/update/apply.go
    blob: d8e9d646d63e
  - path: docs/adr/0031-update-on-windows.md
    blob: 7de9a1888c78
confidence: verified
---

`Config.RemoveStaleBackup` (`source/update/stale.go`) removes `<Target>.old` on any OS, but the pre-run hook calls `removeStaleBackupOnHost(ctx, runtime.GOOS)` (`source/update/checkhooks.go:53`, defined at `stale.go:36`), which does nothing off Windows. Why: Apply returns an unsettled `*Installed` and the caller runs PostUpdate hooks (which may run the new binary) before Discard or Rollback; Apply holds the update lock only around its state record, so a lock cannot guard that window. On Windows the backup of an unsettled update is the updating process's running image and cannot be removed (`*BackupLockedError`), so the hook is safe there; elsewhere Discard always removes the backup and only a crash leaves one, which the next Install replaces. The hook runs before the `SkipUpdateCheck` early return. Its direct `runtime.GOOS` read is a recorded exception to the package's GOOS-through-Config convention (`source/update/AGENTS.md`).
