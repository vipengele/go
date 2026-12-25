---
name: supervisor-stop-context-not-from-run-context
kind: rationale
description: "daemon's stop context derives from the run context through context.WithoutCancel plus the grace period: it keeps the values and drops the cancellation, which has already happened when shutdown begins."
anchors:
  - path: source/daemon/supervisor.go
    blob: 1d523ee9d834
confidence: verified
---

`New` sets `newStopContext(parent)` to `withDeadline(clk, context.WithoutCancel(parent), grace)` (`source/daemon/supervisor.go:175-177`). A context that kept the run context's cancellation would be born cancelled at shutdown and leave no grace; `context.Background` would lose the values, which carry the execution node and what logging writes into records.

`newStartContext(parent)` (`:169-171`) does keep the parent's cancellation and is used at `:565`; the stop one is used at `:377`. Both are fields so tests substitute a hand-cancelled context (`source/daemon/supervisor_test.go:506`) and exercise grace paths with no real clock.
