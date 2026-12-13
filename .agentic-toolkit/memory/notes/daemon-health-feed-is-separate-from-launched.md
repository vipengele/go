---
name: daemon-health-feed-is-separate-from-launched
kind: invariant
description: Supervisor health state lives in a mutex-guarded feed apart from launched, whose fields only Run's goroutine touches, so a health check must read the feed and never launched.
anchors:
  - path: source/daemon/supervisor.go
    blob: 53be86de562e
confidence: verified
---

`launched` is read and written only by the goroutine running `Run`, with no synchronisation (`supervisor.go:755`). Health checks run on any goroutine and read run state through `feed` (`supervisor.go:947-955`), whose fields `mu` guards and which `Run` updates at each transition. A health check that touches `launched` is a data race.

Per the ADR-0025 consequence, the HTTP runner starts last and stops first, so a health route mounted on it stops answering before the work it reports on.
