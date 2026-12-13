---
name: daemon-depguard-admits-clocktest-only-in-test-rules
kind: gotcha
description: daemon's depguard rules admit commons/clock/clocktest only in test-file rules, a new sibling import needs a line in each rule covering the importing file, and systemd.Notify is a no-op off linux.
anchors:
  - path: source/daemon/.golangci.yml
    blob: 4017b2da3f36
  - path: source/daemon/systemd/notify.go
    blob: 5676c51e6719
  - path: source/daemon/clock.go
    blob: 27613bfd1c80
confidence: verified
---

- `source/daemon/.golangci.yml` lists `commons/clock/clocktest` only in test rules (`:54`, `:96`, `:134`), so shipped
  code cannot import the test kit. depguard denies every prefix a rule does not list, so a new sibling import needs
  a line in each rule that covers the importing file.
- `withDeadline` (`source/daemon/clock.go:17`) takes the `context.WithTimeout` shortcut only when `clock.IsSystem`
  (`:18`); see [[manual-clock-fires-synchronously-in-advance]] for why callbacks must not block on `Advance`.
- `systemd.Notify` reports sent=false with a nil error when `runtime.GOOS` is not linux
  (`source/daemon/systemd/notify.go:33-41`), so a test waiting for a datagram through `WithSystemd` must skip off
  linux (`sdNotifySocket`, `source/daemon/systemd_test.go:53`).
