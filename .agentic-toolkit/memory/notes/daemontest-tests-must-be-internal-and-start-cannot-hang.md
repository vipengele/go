---
name: daemontest-tests-must-be-internal-and-start-cannot-hang
kind: gotcha
description: daemon's depguard allows daemontest only to daemoncmd and selfupdate tests, and daemontest.Start returns only on ready or Run's return, so start-timeout tests drive daemon.New directly.
anchors:
  - path: source/daemon/.golangci.yml
    blob: 5de41877c4c5
  - path: source/daemon/daemontest/daemon.go
    blob: 0aae7d144cae
  - path: source/daemon/daemontest/runner.go
    blob: 47c2e7429c31
confidence: suspect
---

- `source/daemon/.golangci.yml:58-83` (`root-tests-also-import-the-test-kits`) lets daemon's own tests import only `commons/clock/clocktest`, `commons/logging/logtest` and `commons/execctx/execctxtest` (`:78-80`) beyond what non-test files may; `go.vipengele.org/daemon/daemontest` appears only in the selfupdate and daemoncmd test rules (`:120`, `:164`). That an external `package daemontest_test` therefore fails lint is an explorer's report and was not re-run; daemontest's own tests are `package daemontest`.
- `daemontest.Start` (`source/daemon/daemontest/daemon.go:50`) adds `WithReady` after the caller's options (`daemon.go:75`) and returns on that hook or on Run returning (`:104-107`). A `HangStart` runner (`runner.go:77`) blocks Start until its context ends or it is released, and the test cannot advance the fake clock before Start returns, so a start-timeout test has to call `daemon.New(...).Run` itself.
- Cleanup releases every `*daemontest.Runner` (`daemon.go:95-102`, `runner.go:162`), so an `IgnoreStop` runner does not hold cleanup for the default grace.
