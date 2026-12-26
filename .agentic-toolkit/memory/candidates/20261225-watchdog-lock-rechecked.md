---
about: "the watchdog still runs the liveness check outside its mutex and pings under it"
saw:
  - source/daemon/usesystemd.go
targets: systemd-watchdog-pings-under-lock-checks-outside
verdict: still-true
---

`watchdog.arm` and `watchdog.disarm` (source/daemon/usesystemd.go) read: live() is called unlocked, ping and
re-arm under the lock. `UseSystemd` reaches both through `watchdog.armSystemd`.
The notify write bound in systemd/notify.go was not re-checked.
