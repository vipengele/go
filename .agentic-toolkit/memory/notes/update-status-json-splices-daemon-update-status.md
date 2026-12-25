---
name: update-status-json-splices-daemon-update-status
kind: gotcha
description: update-status writes one flat JSON object by splicing health.UpdateStatus's own encoding, so a key added to UpdateStatus also appears there and its keys golden file needs regenerating.
anchors:
  - path: source/daemon/daemoncmd/update_status.go
    blob: 1f050a398410
  - path: source/daemon/daemoncmd/testdata/update-status.keys
    blob: 0403e80eee12
  - path: source/daemon/daemoncmd/testdata/status.keys
    blob: b09688c9c332
  - path: source/httpserver/health/health.go
    blob: d2e56066e217
confidence: verified
---

`updateReport.MarshalJSON` (`source/daemon/daemoncmd/update_status.go:167`) emits `source`, then the keys of
`health.UpdateStatus` (`source/httpserver/health/health.go:283`, package `health` of
`go.vipengele.org/httpserver`) as its own `MarshalJSON` (`health.go:314`) writes them, then `daemon_error`.
The splice, `liftUpdate` (`update_status.go:184-201`), finds the first `,"update":{` and the last
`,"daemon_error":`. A key added to the status type therefore shows up in both `/status` and
`update-status`, and both `status.keys` and `update-status.keys` in `source/daemon/daemoncmd/testdata/`
need regenerating (`SPECCHECK_UPDATE=1`, `source/cli/spec/speccheck/speccheck.go:19`).
