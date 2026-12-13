---
name: podman-systemd-boots-degraded-and-crash-loop-never-fails
kind: gotcha
description: systemd as PID 1 in rootless podman on GitHub's ubuntu-latest reports degraded, never running, so waitRunning accepts degraded; the unit's Restart=always means a crash loop cycles instead of reaching failed.
anchors:
  - path: source/daemon/servicetest/podman.go
    blob: 0ba43be6eeaf
  - path: source/daemon/service/systemd_unit.go
    blob: 318b6d2baa9c
confidence: suspect
---

Observed by the explorer on CI in November 2026; not re-run here.

- `waitRunning` accepts `running` and `degraded` (`servicetest/podman.go:265-277`) because the container's
  kernel mounts (binfmt_misc, debugfs and similar) fail and the manager never reports `running`. A check
  that demands `running` never passes there.
- The unit writes `RestartSec=5` (`service/systemd_unit.go:114`) and no StartLimit settings, so default
  limits are not hit and a `/bin/false` unit cycles activating/auto-restart instead of reaching `failed`.
  The driver reports that as `StateFailed` with detail, which the crash-loop scenario waits about 5 s for.
