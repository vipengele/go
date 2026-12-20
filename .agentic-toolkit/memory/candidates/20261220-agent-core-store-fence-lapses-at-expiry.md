---
about: "agent/core's memstore treats a Claim whose expiry has passed as already stale for Commit, Renew and Abort, before any takeover, and storetest.Run leaves that boundary and the abandoned-Turn Admit open"
saw:
  - source/ai/agent/core/memstore/memstore.go
  - source/ai/agent/core/storetest/storetest.go
---

`memstore` tests a Claim with `now.Before(expires)` (`claimed`, `fenced`), so a fence is stale from
the expiry instant on, not from the moment another Admit takes the Turn over. A caller that renews
late re-Admits and gets `Resumed`. `storetest.Run` does not pin this: `testCommitRacesTakeover`
accepts both behaviours, and the suite avoids a clock set exactly on an expiry, so a Store on
database time may choose otherwise without failing it.

An Admit of the message id of an abandoned Turn is `Replayed` with no outgoing messages and appends
nothing in `memstore`; the contract has no admission for it, and starting a Turn would break "never
a second Turn for a message id".
