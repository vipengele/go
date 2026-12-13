---
name: daemon-health-check-has-one-result-for-all-its-kinds
kind: invariant
description: A health check has one pass/fail for all its kinds, so a failing check that includes Liveness makes the snapshot down; the Supervisor registers supervisor.live and supervisor.ready separately for that reason.
anchors:
  - path: source/daemon/health.go
    blob: 51953a31da66
  - path: source/daemon/supervisor.go
    blob: 53be86de562e
  - path: docs/adr/0025-health-is-checked-on-demand-with-distinct-liveness-and-readiness.md
    blob: 9f1d80859bdc
confidence: verified
---

`Health.Snapshot` (`source/daemon/health.go:638-652`) sets `Ready=false` for any failing check and `Live=false` when that check's `Kinds` contains `Liveness`; `!Live` is `down`. A single check carrying both kinds can therefore never report "live but unready": every failure is `down`.

That is why `Supervisor.checks` (`source/daemon/supervisor.go:176-177`) registers `supervisor.live` (Liveness) and `supervisor.ready` (Readiness) as two checks. ADR 0025 (line 94) records the single-check design as rejected. `/livez` runs only checks that include `Liveness`, so a readiness dependency cannot fail the restart probe.
