---
name: health-update-reporter-never-on-the-probe-path
kind: invariant
description: The health UpdateReporter runs only for Snapshot and /status through the same bounded helper as checks; /livez, /readyz and the systemd watchdog use the probe path that never calls it.
anchors:
  - path: source/daemon/health.go
    blob: 51953a31da66
  - path: source/daemon/health_http.go
    blob: 23ffa540aaca
  - path: source/daemon/supervisor.go
    blob: 53be86de562e
confidence: verified
---

- `Health.report` runs the reporter through `bounded` (`health.go:675-676`, helper at `:697`), the same
  helper checks use, with its own `reporterState` (`health.go:433`, `:530`). A change to how a check is
  bounded changes the reporter too.
- `Health.snapshot(ctx, only)` is the probe path (`health.go:600`); `Health.Snapshot` (`:593`) includes
  the reporter. `health_http.go:62-64` picks `h.snapshot` for /livez and /readyz and `h.Snapshot` for
  /status.
- The systemd watchdog calls `s.health.snapshot(context.Background(), Liveness)` (`supervisor.go:411`).
  Routing it through `Snapshot` would put a slow self-update store on the watchdog's path.
