---
about: "the Health model, its handler and the update-status types are package health of go.vipengele.org/httpserver (source/httpserver/health); its deadline helpers are a deliberate second copy of daemon/clock.go"
saw:
  - source/httpserver/health/health.go
  - source/httpserver/health/clock.go
  - source/daemon/clock.go
---

The Health model, its handler and the update-status types are package `health` of
`go.vipengele.org/httpserver` (`source/httpserver/health/health.go`): `health.Health`, `health.New`
and `health.UpdateReporter`. The anchors `source/daemon/health.go` and `source/daemon/health_http.go`
and the daemon `Health`/`NewHealth`/`UpdateReporter` names, which other memory notes still use, name
no file or identifier in the tree; the code those notes describe is this package.

`withDeadline` and `clockContext` in `source/httpserver/health/clock.go` are a second implementation of
the ones in `source/daemon/clock.go`, kept apart because a shared helper would belong in
`commons/clock`, a third module. A fix to one copy has to be made in the other, and each has its own
tests (`source/httpserver/health/clock_test.go`, `source/daemon/clock_test.go`).

The sentinel errors read `health: ...` (`source/httpserver/health/errors.go`), so a check timeout in
`/status` reads `health: check timed out`.
