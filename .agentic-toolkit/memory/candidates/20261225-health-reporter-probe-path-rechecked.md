---
about: "the UpdateReporter stays off the probe path; the probe method is SnapshotOf in httpserver/health"
saw:
  - source/httpserver/health/health.go
  - source/httpserver/health/health_http.go
  - source/daemon/usesystemd.go
targets: health-update-reporter-never-on-the-probe-path
verdict: still-true
---

SnapshotOf (health.go:567) passes update=false; Snapshot (:557) passes true. health_http.go uses SnapshotOf for
/livez and /readyz; the watchdog calls SnapshotOf(ctx, Liveness) through `live` (source/daemon/usesystemd.go). Both checks and reporter go
through bounded (health.go:658).
