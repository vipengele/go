---
name: systemd-account-check-uses-id-not-os-user
kind: rationale
description: "The systemd driver checks Config.User by running `id -u -- <user>` through its runner, not os/user, so NSS and LDAP accounts count and tests can fake the check."
anchors:
  - path: source/daemon/service/systemd.go
    blob: c11466aa178e
confidence: verified
---

`checkAccount` (`source/daemon/service/systemd.go:166`) runs `id -u -- <account>` through the driver's `run` seam (`systemd.go:167`); `(*systemd).checkAccount` (`systemd.go:156`) is called from Install (`systemd.go:265`) before anything is written. `os/user` built without cgo parses only /etc/passwd, so it would refuse accounts systemd itself can run as (NSS, LDAP). The driver never creates an account.
