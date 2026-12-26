---
about: "a pending update whose member waits for ever refuses every later update, and a clean restart does not lead to a rollback; Machine.MarkFailed is the way out"
saw:
  - source/daemon/selfupdate/cycle.go
  - source/daemon/selfupdate/machine.go
  - docs/adr/0099-a-service-reports-its-status-and-an-update-is-confirmed-once-every-member-runs.md
---

The self-update cycle skips its check while the record is pending (source/daemon/selfupdate/cycle.go), and
`Machine.UncountBoot` (source/daemon/selfupdate/machine.go) gives the attempt of a clean stop back. ADR-0099
accepts this in place of a limit on a wait.
