---
name: manual-clock-fires-synchronously-in-advance
kind: gotcha
description: clocktest.Manual runs AfterFunc callbacks synchronously inside Advance, unlike the system clock's own goroutine, so a callback that calls Advance deadlocks.
anchors:
  - path: source/commons/clock/clocktest/manual.go
    blob: 65fb1c8f1732
confidence: verified
---

`Manual.Advance` (`source/commons/clock/clocktest/manual.go:85`) releases `mu` and then runs each due callback on the caller's goroutine; a second mutex `advancing` (`:18`, taken at `:89`) serialises concurrent Advances, so calling `Advance` from a callback deadlocks. `clock.Clock.AfterFunc` documents "its own goroutine" and the system clock honours that, so code that relies on the callback running concurrently with its caller behaves differently under the manual clock (ADR-0040 Consequences). Production callbacks must only lock and signal, or start work with `go`. `AfterFunc(d <= 0)` fires on the next `Advance`, `Advance(0)` included, never inside `AfterFunc`. A negative `Advance` panics (`:87`).
