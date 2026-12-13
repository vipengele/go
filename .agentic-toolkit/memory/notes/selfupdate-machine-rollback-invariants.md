---
name: selfupdate-machine-rollback-invariants
kind: invariant
description: daemon/selfupdate restores the binary before recording rolled_back, compares versions ignoring a leading v, and reads a pending record for another version as a lost rollback.
anchors:
  - path: source/daemon/selfupdate/machine.go
    blob: 7dc09d9f50c0
  - path: docs/adr/0033-a-daemon-self-update-restores-the-binary-before-recording-the-rollback.md
    blob: d2433ddbd49e
confidence: verified
---

`rollBack` calls the `restore` seam inside the same `Store.Update` function that writes `rolled_back` (`source/daemon/selfupdate/machine.go:294-301`), so the binary is back before the record says so; a failed restore leaves the record pending, and a restore followed by a failed save returns true with the error (doc `:148-151`).

`sameVersion` ignores a leading "v" on both sides (`:324`): compared exactly, a build reporting "1.2.3" against tag "v1.2.3" never counts boots and never rolls back.

`Boot` on a pending record whose `ToVersion` is not the running version records `rolled_back` and touches no file (`:164-169`): that repairs a restore whose record write was lost. Making that branch restore or count an attempt breaks the repair. `rollBack` reports true for a record already `rolled_back` for the running version (`:285`), so a rollback another process finished still makes the caller exit.
