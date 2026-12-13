---
name: windows-service-driver-reaches-scm-only-through-the-seam
kind: rationale
description: The Windows service driver is plain Go on every host and reaches the SCM only through the scm seam, with off-Windows calls failing ErrUnsupported; a requested restart is a non-zero service exit the SCM recovery relaunches.
anchors:
  - path: source/daemon/service/windows.go
    blob: 3144b17c645c
  - path: source/daemon/service/scm_other.go
    blob: 2cb48cb53dc6
  - path: source/daemon/service/scm_windows.go
    blob: 2aaab5a13683
  - path: docs/adr/0034-a-requested-restart-on-windows-is-a-non-zero-service-exit.md
    blob: 049a2223b0e0
confidence: verified
---

Only `scm_windows.go` imports golang.org/x/sys; `scm_other.go` fails every call with `ErrUnsupported` (`:30`), so `New(..., WithGOOS("windows"))` succeeds off Windows and each method fails, and the driver logic in `windows.go` is tested on Linux. The SCM is not reached through the exec runner, whose allowlist stays systemctl, launchctl and id.

systemd `Restart=always` and launchd `KeepAlive` relaunch an exit 0; the SCM does not. So a requested restart exits with `daemon.WindowsRestartExitCode`, and Install sets a restart-after-5s recovery action (`windows.go:502` `configure`). Status reads a STOPPED service with that code as `starting` (`windows.go:740` `stopped`), so it keeps reading `starting` after a Stop inside the restart delay. See [[svc-exit-code-only-from-execute]] and [[windows-scm-adapter-bypasses-mgr-create-and-open]].
