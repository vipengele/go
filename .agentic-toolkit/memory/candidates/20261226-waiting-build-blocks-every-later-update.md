---
about: "a pending update whose member waits for ever refuses every later update, and a clean restart does not lead to a rollback; the update-rollback command, or Machine.MarkFailed inside the service, is the way out"
saw:
  - source/daemon/selfupdate/cycle.go
  - source/daemon/selfupdate/machine.go
  - source/daemon/daemoncmd/update.go
  - docs/adr/0099-a-service-reports-its-status-and-an-update-is-confirmed-once-every-member-runs.md
  - docs/adr/0100-the-update-command-follows-the-update-and-restores-what-the-service-cannot.md
---

The self-update cycle skips its check while the record is pending (source/daemon/selfupdate/cycle.go), and
`Machine.UncountBoot` (source/daemon/selfupdate/machine.go) gives the attempt of a clean stop back. ADR-0099
accepts this in place of a limit on a wait. The `update` command leaves such an update pending with a warning
(`follow` in source/daemon/daemoncmd/update.go), and `update-rollback` restores it from outside the service.
