---
name: systemd-status-clean-exit-restart-is-starting
kind: gotcha
description: systemd Status passes restarts=0 to resolve when Result=success, because a requested restart exits 0 and Restart=always brings it back, which would otherwise read as Failed.
anchors:
  - path: source/daemon/service/systemd_status.go
    blob: 4413b044603d
  - path: source/daemon/service/state.go
    blob: 2fc73df78e59
  - path: source/daemon/restart.go
    blob: 63e650dd2027
  - path: source/daemon/service/systemd_unit.go
    blob: 318b6d2baa9c
confidence: verified
---

`resolve(observed, restarts)` (`source/daemon/service/state.go`) reads Starting with restarts > 0 as Failed. A daemon that asks for a restart or applies an update exits 0 (`source/daemon/restart.go`), and the unit's `Restart=always` (`systemd_unit.go`) brings it back with systemd's `NRestarts` counting up. So `source/daemon/service/systemd_status.go:90-97` sets `restarts = 0` when `Result=success` before calling `resolve`, while `Status.Restarts` still reports the real count. A crash loop (Result other than success) keeps its count and reads Failed. `resolve` is shared with the other drivers and stays unchanged. `NRestarts` exists from systemd 235 on; a missing value counts as 0 (`systemd_status.go:66`).
