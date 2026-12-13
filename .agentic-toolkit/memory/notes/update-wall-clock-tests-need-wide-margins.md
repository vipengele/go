---
name: update-wall-clock-tests-need-wide-margins
kind: gotcha
description: update's wall-clock tests flake under -race and parallel load unless each bound has wide slack; bounded-wait tests should block until ctx ends instead of sleeping.
anchors:
  - path: source/update/github_test.go
    blob: f6bbd23d9dd3
  - path: source/update/background_test.go
    blob: 6ad2ec20d952
confidence: suspect
---

`TestGitHubSource_TimeoutIsPerRequest` (`source/update/github_test.go`) failed under `go test -race -shuffle=on ./...` with 300ms sleeps under a 500ms Timeout, and now sleeps 1.1s under 2s: a sleep never returns early, so only the per-request slack must be wide. Tests asserting a bound (Timeout, CheckWait) should use a handler or `updatetest.Slow` gate that blocks until the request context ends, with short deadlines and a generous elapsed ceiling (`< 1s`). Tests that need a check to finish within CheckWait use `CheckWait = 2s` (`bgConfig` in `background_test.go`). Do not assert `runtime.NumGoroutine` next to an httptest server; `Finish` returning proves the goroutine was joined. `TestGitHubSource_TimeoutIsPerRequest` still leaves only 0.9s of slack per request (`timeout = 2s`, `delay = 1100ms`, `github_test.go:744-745`); one full-suite run failed it with `context deadline exceeded` while it passed 5/5 alone, so treat a lone failure as load and widen the gap (larger timeout, same delay) if it recurs. For a per-page timeout property, do not sleep: `deadlineTransport` (`github_test.go:1499`, used near `:1527`) records each request's context deadline and the test asserts page 2's deadline is later than page 1's, which a single shared timeout could not produce; a sleep-based version of that test passed alone and timed out on page 2 in the full run. These were observed flakes recorded by an earlier session; the exact current values were not re-run.
