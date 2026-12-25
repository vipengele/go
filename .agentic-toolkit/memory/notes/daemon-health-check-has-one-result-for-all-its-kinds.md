---
name: daemon-health-check-has-one-result-for-all-its-kinds
kind: invariant
description: A health check has one pass/fail for all its kinds, so a failing check that includes Liveness makes the snapshot down; the Supervisor registers supervisor.live and supervisor.ready separately for that reason.
anchors:
  - path: source/httpserver/health/health.go
    blob: d2e56066e217
  - path: source/daemon/supervisor.go
    blob: 1d523ee9d834
  - path: docs/adr/0025-health-is-checked-on-demand-with-distinct-liveness-and-readiness.md
    blob: 1bff53915b41
confidence: verified
---

`Health.collect` (`source/httpserver/health/health.go:646-660`), behind both `Snapshot` and `SnapshotOf`, sets `Ready=false` for any failing check and `Live=false` when that check's `Kinds` contains `Liveness`; `!Live` is `StateDown`. A single check carrying both kinds can therefore never report "live but unready": every failure is `down`.

That is why `Supervisor.checks` (`source/daemon/supervisor.go:191-192`) registers `supervisor.live` (Liveness) and `supervisor.ready` (Readiness) as two checks. ADR 0025 (lines 97-100) records the single-check design as rejected. `/livez` runs only checks that include `Liveness` (`source/httpserver/health/health_http.go:43-45`), so a readiness dependency cannot fail the restart probe.
