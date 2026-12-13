---
name: watchinterrupts-closed-channel-must-be-nilled
kind: gotcha
description: watchInterrupts sets its local interrupts to nil when the channel closes; without that line the select spins, and no test catches its removal.
anchors:
  - path: source/cli/core/execute.go
    blob: 079951bfbbeb
confidence: verified
---

In `watchInterrupts` (`source/cli/core/execute.go:345-371`) the `!ok` branch assigns `interrupts = nil` (`:358`) so the `select` stops receiving from a closed channel on every pass. Deleting it makes the goroutine busy-spin; the closed-channel test only checks that no interrupt is delivered, not the spin. Signals themselves are registered once, in `notifyInterrupts` (`execute.go:80`) under `executeProcess`; `ExecuteArgs` must never call `signal.Notify` because it is process-global.
