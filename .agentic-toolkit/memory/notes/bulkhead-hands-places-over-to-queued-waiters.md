---
name: bulkhead-hands-places-over-to-queued-waiters
kind: invariant
description: The bulkhead hands a released place straight to the first queued waiter without freeing it, and each waiter owns one clock AfterFunc, so Pending() equals the queue length.
anchors:
  - path: source/resilience/bulkhead.go
    blob: 46dffc18785b
confidence: verified
---

- `release` (`source/resilience/bulkhead.go:189`) does not decrement `inUse` when a waiter is queued: it removes the
  front waiter via `leave` and sends `bulkheadGranted` (`:199`), so a new caller can never overtake the queue.
- `leave` (`:182`) removes from the list, nils `elem` and stops the timer; per the explorer every send on the
  waiter's buffered `signal` follows it under `mu`, so after `elem == nil` the channel holds exactly one outcome.
  A caller whose context ends reads that outcome, and a granted place is given back by `settle`.
- Each waiter registers one `Clock.AfterFunc` (`:136`), so `clocktest.Manual.Pending()` is the queue length. The
  callback `expire` only locks and signals, because `Manual.Advance` runs it synchronously
  (see [[manual-clock-fires-synchronously-in-advance]]).
