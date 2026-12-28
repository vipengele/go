---
about: "a self-update Record is read and rewritten by the older build after a rollback, so a new field must be optional"
saw:
  - "adding FailedRounds to the self-update record"
---

After a rollback the restored, older binary reads the record the newer build wrote: `Boot`, the Service's
check and `Begin` all load it (`source/daemon/selfupdate/machine.go`, `source/daemon/selfupdate/cycle.go`).
`FileStore.read` (`source/daemon/selfupdate/store.go`) decodes without refusing unknown keys, so a new key of `Record`
(`source/daemon/selfupdate/record.go`) does not make the record corrupt for that build, but its next write drops
the key. A field must therefore be `omitzero` and safe to lose; a new `Status` name is not, since
`Status.UnmarshalText` refuses any name it does not know and the older build then fails its Boot.
