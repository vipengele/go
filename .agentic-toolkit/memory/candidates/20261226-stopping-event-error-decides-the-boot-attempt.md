---
about: "every way a Host stops for a failure must put that failure in EventStopping.Err, or UseUpdateGuard takes the boot attempt back and a build that fails on every boot is never rolled back"
saw:
  - source/daemon/useupdate.go
  - source/host/engine.go
  - source/host/group.go
---

`bootCompanion` (source/daemon/useupdate.go) calls `UncountBoot` at `EventStopping` when `Err` is nil and
the members not running or completed are only waiting. Two failures belong to no member's exit: a late
`Host.Add` (`tree.fail`) and a late `Group.Add` or a companion failure after the Group's `Done` closed
(`tree.stopFor`, called by `Group.stopAll` in source/host/group.go). `engine.shutdown` joins both into `Err`.
