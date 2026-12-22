---
name: agent-store-fence-is-stale-from-claim-expiry
kind: invariant
description: An agent Store refuses a fence from its Claim's expiry instant even when nobody took the Turn over, and an abandoned Turn's message id is Replayed with no outgoing; storetest holds every Store to both.
anchors:
  - path: source/ai/agent/core/store.go
    blob: 50fbe2ec7e39
  - path: source/ai/agent/core/memstore/memstore.go
    blob: 243587070a03
  - path: source/ai/agent/core/storetest/storetest.go
    blob: c6c290b723c6
confidence: verified
---

A fence does not stay good until someone else takes the Turn: `Commit`, `Renew` and `Abort` return
`ErrStaleFence` from the expiry on, taken over or not (`source/ai/agent/core/store.go:71-97`). A Store
that only compares fence tokens is wrong. `memstore` tests `now.Before(t.expires)`, so the expiry
instant itself is already stale (`source/ai/agent/core/memstore/memstore.go:74-76`, used by `fenced`,
`:146-154`). `testLapsedFenceRefused` advances the clock by exactly the lease
(`source/ai/agent/core/storetest/storetest.go:531-537`), so a `<=` comparison fails the suite;
`testCommitRacesTakeover` (`:909`) covers the race with a resuming Admit.

A caller that is late repeats `Admit`: `Resumed` carries a new fence, while `Replayed` or `InProgress`
means nothing is left to write under the old one (`store.go:76-80`).

An `Admit` of an abandoned Turn's message id is `Replayed` with no outgoing messages and appends
nothing (`store.go:18-19`, `memstore.go:91-93`, `testAbandonedTurnReplaysEmpty` at
`storetest.go:447`), because a Store never starts a second Turn for a message id (`store.go:57-58`). So
an empty `Replayed` does not mean the Turn completed with an answer.
