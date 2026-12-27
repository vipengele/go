---
about: "Starting or ending a hold of a run's interrupts is a message to the watcher goroutine, so it settles the values the watcher has taken, not a signal still in the buffers of notifyInterrupts"
saw:
  - source/cli/core/execute.go
  - source/cli/core/internal/interrupt/interrupt.go
  - source/cli/core/execute_editor_test.go
---

`watchInterrupts` (`source/cli/core/execute.go`) receives the start and the end of a hold on an
unbuffered channel, in the same `select` as the interrupts. A value it has taken is settled before
`interrupt.Hold` or its release returns. The tests in `execute_editor_test.go` rest on this: they send on
an unbuffered `Interrupts` channel and need no sleep. A flag the watcher reads after the receive would
leave the test a race between the receive and the read.

A real signal first passes `sigs` and `interruptc` of `notifyInterrupts`, each with room for two values.
One still in there when the release is taken acts as an interrupt after the hold.
