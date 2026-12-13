---
name: update-backup-locked-needs-goos-gate
kind: gotcha
description: update decides a backup is locked from Config.GOOS plus raw errnos 5 and 32, because the same numbers are EIO and EPIPE on Linux and syscall.ERROR_SHARING_VIOLATION exists only on Windows.
anchors:
  - path: source/update/install.go
    blob: c358d0099539
confidence: verified
---

`backupLocked(goos, err)` (`source/update/install.go:283`) returns false unless `goos` is `windows`, then matches `syscall.Errno` 5 or 32 (`windowsAccessDenied`, `windowsSharingViolation`, `:18-19`; match at `:293`). The constants are declared by hand because `syscall.ERROR_SHARING_VIOLATION` is not defined off Windows, and `Install` keeps one code path for every OS with no `_windows.go` source file. Dropping the GOOS gate would classify a Linux EIO or EPIPE from removing the backup as "locked". Access denied is matched because deleting a running exe reports it, so a real ACL denial on Windows also reads as locked.
