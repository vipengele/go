---
name: daemon-snapshot-timeout-test-flakes
kind: gotcha
description: TestSnapshotTimeout in source/daemon/health_test.go flakes because it requires a timed-out check's Duration to be at least the 1ms timeout and was once seen at about 600µs.
anchors:
  - path: source/daemon/health_test.go
    blob: 1b786553c7ad
confidence: suspect
---

The assertion `r.Duration < time.Millisecond` (`source/daemon/health_test.go:156`) after `WithCheckTimeout(time.Millisecond)` (`:134`) failed once under `go test -race -shuffle=on ./...` with `Duration = 601.899µs`; it passed on rerun and with `-count=20`. A lone failure of this test is probably this flake, not a regression. Seen once by an earlier session; not reproduced here.
