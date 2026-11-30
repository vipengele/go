---
about: "daemon's clock seam is commons/clock.Clock; clocktest.Manual fires AfterFunc synchronously, which the selfupdate Runner and the depguard rules are built around, and systemd notify is a no-op off linux"
saw:
  - source/daemon/clock.go
  - source/daemon/selfupdate/runner.go
  - source/daemon/.golangci.yml
  - source/daemon/systemd_test.go
  - source/daemon/systemd/notify.go
  - source/commons/clock/clocktest/manual.go
  - docs/adr/0040-the-shared-clock-lives-in-commons.md
---

- daemon declares no clock type: every clock option takes `clock.Clock` of `commons/clock`, defaults to
  `clock.System()`, and `withDeadline` (clock.go) takes the `context.WithTimeout` shortcut only when
  `clock.IsSystem` is true. `IsSystem` is false for nil and for wrappers, so nil defaults are handled by each
  caller (`WithClock(nil)` errors, `WithHealthClock(nil)` is the system clock).
- `clocktest.Manual.AfterFunc` runs its callback synchronously inside `Advance`, and `Advance` is serialised. A
  production AfterFunc callback must not block on the test goroutine or call `Advance`: selfupdate's runner
  `fire` (selfupdate/runner.go) marks the cycle running under its lock and starts it with `go`, so `Stop` and
  reload wait on the flag, not on the callback. Tests wait for armed timers with a `Pending()` poll, not a
  blocking call.
- depguard (source/daemon/.golangci.yml) denies every `go.vipengele.org/` prefix a rule does not list. The root
  package has separate rules for non-test files and for test files; only the test rules admit `clocktest`, so
  shipped code can never import the test kit. A new sibling import needs a line in each rule that covers the
  importing file.
- `systemd.Notify` sends nothing when `runtime.GOOS != "linux"` (systemd/notify.go), so any test that waits for a
  datagram through `WithSystemd` must skip off linux (`sdNotifySocket` in systemd_test.go). Writing to a full
  unixgram socket blocks to the deadline on linux but fails at once with ENOBUFS on darwin. CI runs only
  linux and windows, so a macOS-only test failure is not caught there.
