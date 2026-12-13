---
name: supervisor-stop-context-not-from-run-context
kind: rationale
description: daemon's default stop context is built from context.Background plus the grace period, never from the run context, which is already cancelled when shutdown begins.
anchors:
  - path: source/daemon/supervisor.go
    blob: 53be86de562e
confidence: verified
---

`New` sets `newStopContext` to `withDeadline(clk, context.Background(), grace)` (`source/daemon/supervisor.go:160-162`), because a context derived from the run context would be born expired at shutdown. `newStartContext(parent)` (`:154`) does derive from the parent and is used at `:497`. Both are fields so tests substitute a hand-cancelled context and exercise grace paths with no real clock.
