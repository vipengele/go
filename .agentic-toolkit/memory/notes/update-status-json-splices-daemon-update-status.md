---
name: update-status-json-splices-daemon-update-status
kind: gotcha
description: update-status writes one flat JSON object by splicing daemon.UpdateStatus's own encoding, so a key added to UpdateStatus also appears there and its keys golden file needs regenerating.
anchors:
  - path: source/daemon/daemoncmd/update_status.go
    blob: daad259c5dd1
  - path: source/daemon/daemoncmd/testdata/update-status.keys
    blob: 0403e80eee12
  - path: source/daemon/health.go
    blob: 51953a31da66
confidence: verified
---

`updateReport.MarshalJSON` (`update_status.go:166`) emits `source`, then the keys of
`daemon.UpdateStatus` as its own `MarshalJSON` writes them, then `daemon_error` (`:163-165`); the splice
finds the first `,"update":{` and the last `,"daemon_error":` (`:181-192`). A key added to the status
type in `health.go` therefore shows up in both `/status` and `update-status`, and both
`testdata/status.keys` and `testdata/update-status.keys` need regenerating (`SPECCHECK_UPDATE=1`).
