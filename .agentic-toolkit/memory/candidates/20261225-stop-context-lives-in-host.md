---
about: "the stop context is host's: the run context without its cancellation, bounded by one grace period, not context.Background; daemon has no Supervisor"
saw:
  - source/host/engine.go
targets: supervisor-stop-context-not-from-run-context
verdict: now-false
---

`engine.shutdown` (source/host/engine.go) stops every member under
`withDeadline(clock, context.WithoutCancel(ctx), grace, context.DeadlineExceeded)`. It keeps the run
context's values and drops its cancellation.
