---
name: health-update-reporter-never-on-the-probe-path
kind: invariant
description: The health UpdateReporter runs only for Snapshot and /status, through the same bounded helper as checks; /livez, /readyz and the systemd watchdog use SnapshotOf, which never calls it.
anchors:
  - path: source/httpserver/health/health.go
    blob: d2e56066e217
  - path: source/httpserver/health/health_http.go
    blob: 926168e6facc
  - path: source/daemon/supervisor.go
    blob: 1d523ee9d834
confidence: verified
---

- `Health.report` runs the reporter through `bounded` (`source/httpserver/health/health.go:683-685`, helper
  at `:705`), the same helper checks use, with its own `reporterState` (`health.go:433`, `:535`). A change to
  how a check is bounded changes the reporter too.
- `Health.SnapshotOf(ctx, kinds...)` is the probe path (`health.go:608`): it calls `collect` with update
  false. `Health.Snapshot` (`:598`) includes the reporter. `source/httpserver/health/health_http.go:61-65`
  picks `SnapshotOf` for /livez and /readyz and `Snapshot` for /status.
- The systemd watchdog calls `s.health.SnapshotOf(ctx, health.Liveness).Live`
  (`source/daemon/supervisor.go:470`), with the run's context stripped of its cancellation (`:458`).
  Routing it through `Snapshot` would put a slow self-update store on the watchdog's path.
