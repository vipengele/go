---
about: "The bulkhead hands a released place straight to the first queued waiter without freeing it, each waiter owns one clock AfterFunc so Pending() is the queue length, and a waiter's signal channel is written only by whoever removes it from the queue, under the mutex"
saw:
  - source/resilience/bulkhead.go
  - source/resilience/bulkhead_test.go
---

- `release` (`source/resilience/bulkhead.go`) does not decrement `inUse` when a waiter is queued: it pops
  the front waiter and sends `bulkheadGranted`, so a new caller can never overtake the queue.
- `leave` (remove from the list, set `elem` to nil, stop the timer) is the only way out of the queue and
  every send on `signal` follows it under the lock, so the buffered channel always holds exactly one
  outcome once `elem` is nil. A caller whose context ends reads that outcome with `<-w.signal` after
  seeing `elem == nil`; a granted place is then given back by `settle`.
- The timer callback only locks and signals, because `clocktest.Manual.Advance` runs it synchronously.
  Listeners run after the lock is released (`refuse` is never called under `mu`).
- `TestBulkheadNeverLeaksAPlaceWhenAContextEndsAsItIsHandedOver` races release against cancel to cover
  the hand-over branch.
