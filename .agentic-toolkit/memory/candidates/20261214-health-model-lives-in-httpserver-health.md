---
about: "the Health model the daemon notes anchor on source/daemon/health*.go is source/httpserver/health, and its deadline helpers are a deliberate second copy of daemon/clock.go"
saw:
  - source/httpserver/health/health.go
  - source/httpserver/health/clock.go
  - source/daemon/clock.go
---

The Health model, its handler and the update-status types live in `source/httpserver/health`
(module `go.vipengele.org/httpserver`), not in `source/daemon`. Notes anchored on
`source/daemon/health.go`, `health_http.go` or the daemon `Health`/`NewHealth`/`UpdateReporter` names
describe code that is now `health.Health`, `health.New` and `health.UpdateReporter`
(`source/httpserver/health/health.go`).

`withDeadline` and `clockContext` in `source/httpserver/health/clock.go` are a second implementation of
the ones in `source/daemon/clock.go`, kept apart because a shared helper would belong in
`commons/clock`, a third module. A fix to one copy has to be made in the other, and each has its own
tests (`source/httpserver/health/clock_test.go`, `source/daemon/clock_test.go`).

The sentinel errors read `health: ...` (`source/httpserver/health/errors.go`), so a check timeout in
`/status` reads `health: check timed out`, not `daemon: health check timed out`.
