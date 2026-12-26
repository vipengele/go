---
about: "launchctl bootout exit 36 (EINPROGRESS) is an unload under way in the launchd driver, and an Uninstall whose unload wait fails cannot be retried"
saw:
  - source/daemon/service/launchd.go
  - source/daemon/daemoncmd/service.go
---

`bootout` (`source/daemon/service/launchd.go`) returns nil on exit 36 as on 3 and 113, and `waitUnloaded`
decides for `Install`, `Stop` and `Uninstall`. Like the other codes, 36 comes from public reports and is not
checked on hardware, which the note `launchd-exit-codes-are-unverified-on-hardware` covers for 113, 3 and 5.

`Uninstall` removes the plist before it waits, on purpose, and the plist is the driver's only record that the
job is installed. After a failed wait a second `Uninstall` returns `ErrNotInstalled` with no launchctl call, and
the `uninstall` command (`source/daemon/daemoncmd/service.go`) answers "not installed; nothing to remove" with
exit 0.
