---
about: "daemon's stop context is the run context without its cancellation, not context.Background"
saw:
  - source/daemon/supervisor.go
targets: supervisor-stop-context-not-from-run-context
verdict: now-false
---

supervisor.go:175-176: newStopContext returns withDeadline(clk, context.WithoutCancel(parent), grace). It keeps
the run context's values and drops its cancellation.
