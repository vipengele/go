---
name: daemon-stuck-health-check-is-not-rerun
kind: gotcha
description: "A health check whose abandoned run has not returned is not started again: Snapshot reports it failed with ErrCheckTimeout and Duration 0 without calling it."
anchors:
  - path: source/daemon/health.go
    blob: 51953a31da66
  - path: source/daemon/health_test.go
    blob: 1b786553c7ad
confidence: verified
---

When a check's timeout or the request context ends, `bounded` (`source/daemon/health.go:697`) abandons its goroutine, which keeps running until the `Check` returns. Snapshots run per `/livez`, `/readyz` and `/status` request with no cache, so re-running a check that ignores its context would leak a goroutine per probe.

Each registered check has a `*checkState` (`health.go:458`) counting abandoned runs that have not returned. While it is above zero, `bounded` fails at once with `ErrCheckTimeout: an earlier run is still running` and Duration 0 (`health.go:700`), without calling the check; `health_test.go:288` pins Duration 0. Only an abandoned run blocks: concurrent snapshots whose runs finish in time still overlap. `checkState.idleChan` (`health.go:482`) lets tests wait for the abandoned run without sleeping.
