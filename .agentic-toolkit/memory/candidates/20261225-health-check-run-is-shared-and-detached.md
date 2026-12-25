---
about: "a health check has one run at a time, shared by concurrent snapshots and detached from every caller's cancellation; only a run past its own timeout blocks the check"
saw:
  - source/httpserver/health/health.go
  - docs/adr/0025-health-is-checked-on-demand-with-distinct-liveness-and-readiness.md
targets: daemon-stuck-health-check-is-not-rerun
verdict: now-false
---

The note's core holds (a check whose run outlasted its timeout and has not returned is not called again, and
fails with ErrCheckTimeout and Duration 0), but its mechanism does not. The code is in httpserver/health, and
callState (health.go:466) replaces checkState and idleChan: it holds the one call in progress, not a count.

- A caller's end abandons nothing: bounded (health.go:658) returns context.Cause(ctx) to that caller and the call
  goes on. Tying the run to the caller's context lets a client that drops probes fail everybody else's.
- Snapshots whose runs overlap in time share one call (join, health.go:686); they never run in parallel. The
  UpdateReporter goes through the same path.
- "Stuck" is derived when a caller joins (c.ctx.Err() != nil, health.go:690), so a run every caller left still
  counts once its timeout passes, with no watcher goroutine.
- The call leaves the state before its waiters are released (health.go:711), so the next sequential snapshot runs
  the check afresh; daemon's tests that snapshot right after a phase change rely on that.
- The run's context keeps the starting caller's values and drops its security context (health.go:700), since the
  result reaches callers of other principals.
