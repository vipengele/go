---
name: daemon-holder-record-is-separate-from-the-lock-file
kind: rationale
description: "The daemon keeps its holder record in instance.holder beside instance.lock because a pid cannot be read from a LockFileEx-locked file on Windows (unverified: CI only cross-compiles Windows)."
anchors:
  - path: source/daemon/instance.go
    blob: bbae3b1f382c
  - path: source/filelock/lock_windows.go
    blob: 23d2c62fc131
confidence: suspect
---

The Windows lock is `LockFileEx` exclusive (`lock_windows.go:37`) and `ERROR_LOCK_VIOLATION` means held (`:40`). The claim that another process cannot read a locked file there is Win32 semantics and was not exercised: CI only cross-compiles with `GOOS=windows go vet`. That is why the holder record is a separate file, `instance.holder` (`instance.go:20`), and the lock alone decides who runs. `TryLock` is the fail-fast path, wrapping `ErrLocked` (`filelock.go:18,76`).
