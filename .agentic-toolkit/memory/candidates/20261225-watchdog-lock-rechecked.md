---
about: "the watchdog still runs the liveness check outside its mutex and pings under it"
saw:
  - source/daemon/supervisor.go
targets: systemd-watchdog-pings-under-lock-checks-outside
verdict: still-true
---

supervisor.go arm (:488) and disarm (:523) read: live() is called unlocked, ping and re-arm under the lock.
The notify write bound in systemd/notify.go was not re-checked.
