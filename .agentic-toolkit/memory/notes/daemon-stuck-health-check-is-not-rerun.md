---
name: daemon-stuck-health-check-is-not-rerun
kind: gotcha
description: "A health check whose abandoned run has not returned is not started again: Snapshot reports it failed with ErrCheckTimeout and Duration 0 without calling it."
anchors:
  - path: source/httpserver/health/health.go
    blob: d2e56066e217
  - path: source/httpserver/health/health_test.go
    blob: 6ce0df88a1a4
confidence: verified
---

When a check's timeout or the request context ends, `bounded` (`source/httpserver/health/health.go:705`) abandons its goroutine (`:735-737`), which keeps running until the `Check` returns. Snapshots run per `/livez`, `/readyz` and `/status` request with no cache, so re-running a check that ignores its context would leak a goroutine per probe.

Each registered check has a `*checkState` (`health.go:463`) counting abandoned runs that have not returned. While it is above zero, `bounded` fails at once with `ErrCheckTimeout: an earlier run is still running` and Duration 0 (`health.go:707-709`), without calling the check; `health_test.go:313` pins Duration 0. Only an abandoned run blocks: concurrent snapshots whose runs finish in time still overlap. `checkState.idleChan` (`health.go:487`) lets tests wait for the abandoned run without sleeping.
