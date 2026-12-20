---
about: "A daemon Run that returns before the start phase (instance lock not acquired, update guard rollback or Boot error) never stops a Runner, so the telemetry Runner's Stop never flushes and the tool must call Telemetry().Shutdown itself"
saw:
  - source/daemon/supervisor.go
  - source/daemon/telemetry/runner.go
  - source/daemon/telemetry/setup.go
---

`runRooted` in `source/daemon/supervisor.go` returns before `start` when `AcquireInstance` fails or
`bootUpdate` returns an error (a rollback included). No Runner is started or stopped, so the
telemetry Runner (`source/daemon/telemetry/runner.go`), whose `Stop` is the only place the Result
shuts the Telemetry down, never flushes: the `daemon.update` span of a rollback stays in the batcher
and is lost at the restart. `Telemetry.Shutdown` is idempotent, so a tool calls
`Result.Telemetry().Shutdown` after `Run` returns (`TestShutdownAfterARunThatEndsBeforeAnyRunnerStartsExportsTheUpdateSpan`).

The observer's `error.type` is a sentinel or type name only (`errType` in
`source/daemon/telemetry/observer.go`): error text can carry a credential and spans bypass the
Redacting logger.
