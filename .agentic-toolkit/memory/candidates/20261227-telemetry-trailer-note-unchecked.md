---
about: "the telemetry trailer-restore note was not re-checked"
saw:
  - source/httpclient/telemetry/filter.go
targets: httpclient-telemetry-restores-url-and-trailer-inside-otelhttp
verdict: unchecked
---

Stale; the task concerned a new GitHub client and did not read `sendStripped`/`sendOriginal`.
