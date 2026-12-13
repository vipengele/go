---
name: daemon-clock-context-carries-no-cause
kind: gotcha
description: With any clock but the system one, daemon's withDeadline returns a custom clockContext that has no cancel cause, so context.Cause on it can be nil after expiry.
anchors:
  - path: source/daemon/clock.go
    blob: 27613bfd1c80
  - path: source/daemon/health.go
    blob: 51953a31da66
confidence: verified
---

`withDeadline` (`source/daemon/clock.go:17`) is `context.WithTimeout` only when `clock.IsSystem(clk)` (`clock.go:18`). For any other clock it returns a `*clockContext` (`clock.go:22`) whose `Err()` is `context.DeadlineExceeded` once the timer fires (`clock.go:73`, `:38`) but which is not a std cancelCtx: its `Value` delegates to the parent (`clock.go:80`), so `context.Cause` on it walks to the parent's cause, which can be nil after expiry.

Code that must tell a check's own timeout from the caller's cancellation therefore decides from `Err()` of each context (check ctx `DeadlineExceeded` while the caller's ctx is live) and reads `Cause` only from the caller's ctx; `source/daemon/health.go` does this in its `endedErr`. A test using a manual clock that asserts `context.Cause` on a daemon-built context gets nil where the system clock would give a cause.

The seams (`Clock`, `WithClock`, `WithHealthClock`, `WithReady`) are specified in `docs/adr/0028-lifecycle-time-and-readiness-are-injectable-seams.md`.
