---
about: "one result per health check for all its kinds still holds, now in httpserver/health"
saw:
  - source/httpserver/health/health.go
  - source/daemon/supervisor.go
targets: daemon-health-check-has-one-result-for-all-its-kinds
verdict: still-true
---

collect (health.go:573) clears Ready for any failing check and Live when its kinds include Liveness.
supervisor.go checks (:189) registers supervisor.live and supervisor.ready separately.
