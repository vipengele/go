---
about: "service.StateStopped does not say that somebody stopped the service: it also covers one on its way down and a restart that ended halfway"
saw:
  - source/daemon/service/systemd_status.go
  - source/daemon/service/windows.go
  - source/daemon/daemoncmd/update.go
---

The systemd driver maps `deactivating` to `StateStopped` (source/daemon/service/systemd_status.go), and the
Windows one maps a stop that is pending to it (source/daemon/service/windows.go). The Windows `Restart` is a
stop, a bounded wait and a start, so a slow stop leaves the service stopped with nothing to start it again.

The `update` command therefore restores the update of every service that does not run at its time limit
(`follow` in source/daemon/daemoncmd/update.go). Leaving a stopped service alone, as an operator's choice,
leaves one down after a restart that ended halfway, or crashing on a broken build.
