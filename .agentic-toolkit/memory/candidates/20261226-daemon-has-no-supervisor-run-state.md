---
about: "daemon has no Supervisor and no launched value; UseHealth keeps the run state the checks read"
saw:
  - source/daemon/usehealth.go
  - source/daemon/feed.go
targets: daemon-health-feed-is-separate-from-launched
verdict: now-false
---

source/daemon/supervisor.go does not exist. `UseHealth` (source/daemon/usehealth.go) follows the
Host's events, and the phases its checks report are in source/daemon/feed.go.
