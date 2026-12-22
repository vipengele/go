---
name: daemon-clock-context-carries-no-cause
kind: gotcha
description: With any clock but the system one, withDeadline (two identical copies, daemon/clock.go and httpserver/health/clock.go) returns a custom clockContext with no cancel cause, so context.Cause on it can be nil after expiry.
anchors:
  - path: source/daemon/clock.go
    blob: 27613bfd1c80
  - path: source/httpserver/health/clock.go
    blob: 91fd1d78e7f5
  - path: source/httpserver/health/health.go
    blob: d2e56066e217
confidence: verified
---

`withDeadline` (`source/daemon/clock.go:17`) is `context.WithTimeout` only when `clock.IsSystem(clk)` (`clock.go:18`). For any other clock it returns a `*clockContext` (`clock.go:22`) whose `Err()` is `context.DeadlineExceeded` once the timer fires (`clock.go:73`, `:38`) but which is not a std cancelCtx: its `Value` delegates to the parent (`clock.go:80`), so `context.Cause` on it walks to the parent's cause, which can be nil after expiry.

The health model moved to package `health` of `go.vipengele.org/httpserver` (ADR-0049), which carries a second, line-for-line copy of `withDeadline`/`clockContext` (`source/httpserver/health/clock.go:17`, `:52`, `:73`, `:80`), each with its own tests (`clock_test.go` in both directories). A fix to one copy has to be made in the other.

Code that must tell a check's own timeout from the caller's cancellation therefore decides from `Err()` of each context (check ctx `DeadlineExceeded` while the caller's ctx is live) and reads `Cause` only from the caller's ctx; `Health.endedErr` does this (`source/httpserver/health/health.go:754-762`). A test using a manual clock that asserts `context.Cause` on such a context gets nil where the system clock would give a cause.

The seams are `daemon.WithClock`/`WithReady` (`source/daemon/option.go:82`, `:99`) and `health.WithClock` (`health.go:403`); see `docs/adr/0028-lifecycle-time-and-readiness-are-injectable-seams.md`.
