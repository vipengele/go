---
about: "agent/core's Store contract makes a fence stale from its Claim's expiry, whether or not another Admit took the Turn over, and an Admit of an abandoned Turn's message id is Replayed with no outgoing; storetest.Run pins both"
saw:
  - source/ai/agent/core/memstore/memstore.go
  - source/ai/agent/core/storetest/storetest.go
  - source/ai/agent/core/store.go
---

`memstore` tests a Claim with `now.Before(expires)` (`claimed`, `fenced`), so Commit, Renew and
Abort refuse a fence from the expiry instant on, not from the moment another Admit takes the Turn
over; a caller that renews late repeats Admit to learn the Turn's state (`Resumed` returns a new fence for a Turn still running; `Replayed` or `InProgress` means nothing is left to write). The contract says so
(`ErrStaleFence`, `Store.Renew`) and `storetest.Run` holds every Store to it
(`testLapsedFenceRefused`, `testCommitRacesTakeover`). `testLapsedFenceRefused` sets the clock
exactly on the Claim's expiry, so the suite holds every Store, one on database time included, to a
fence that is already stale at that instant.

An Admit of the message id of an abandoned Turn is `Replayed` with no outgoing messages and appends
nothing: the contract has no admission for it, and starting a Turn would break "never a second Turn
for a message id" (`testAbandonedTurnReplaysEmpty`).
