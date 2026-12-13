---
name: systemd-watchdog-pings-under-lock-checks-outside
kind: invariant
description: The Supervisor's watchdog runs the liveness check outside its mutex but pings and re-arms under it, so disarm never waits on a check and nothing is sent after disarm returns.
anchors:
  - path: source/daemon/supervisor.go
    blob: 53be86de562e
  - path: source/daemon/systemd/notify.go
    blob: 5676c51e6719
confidence: verified
---

In `watchdog.arm` (`source/daemon/supervisor.go:426`) a tick reads `stopped` under the lock (`:429-431`), runs `live()` without it (`:435`), then re-checks `stopped`, pings and re-arms under the lock (`:437-445`). `disarm` (`:458`) sets `stopped` and stops the armed tick under the same lock. Moving the ping outside the lock would allow a WATCHDOG=1 after `disarm` returns; holding the lock across `live()` would delay shutdown by up to the health check timeout. The ping may sit under the lock because `systemd.Notify` bounds each write with `notifyTimeout` (`source/daemon/systemd/notify.go:11`), so a stalled NOTIFY_SOCKET receiver delays `disarm` by about a second at most.
