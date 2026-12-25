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

A sleep never returns early, so only the slack between a sleep and the timeout above it must be wide: 300ms sleeps under a 500ms timeout are too tight under `-race` and load. `TestGitHubSource_TimeoutIsPerRequest` sleeps 1.1s per request under a 2s timeout (`source/update/github_test.go:744-745`), which leaves 0.9s of slack. One full-suite run still failed it with `context deadline exceeded` while it passed 5/5 alone, so treat a lone failure as load and widen the gap (larger timeout, same delay) if it recurs.

Tests asserting a bound (Timeout, CheckWait) should use a handler or `updatetest.Slow` gate that blocks until the request context ends, with short deadlines and a generous elapsed ceiling (`< 1s`). Tests that need a check to finish within CheckWait use `maxCheckWait`, 2s (`bgConfig`, `source/update/background_test.go:97-108`; `source/update/config.go:47`). Do not assert `runtime.NumGoroutine` next to an httptest server; `Finish` returning proves the goroutine was joined.

For a per-page timeout property, do not sleep: `deadlineTransport` (`github_test.go:1499`, used at `:1527`) records each request's context deadline and the test asserts page 2's deadline is later than page 1's, which a single shared timeout could not produce.

The flakes were observed by earlier sessions and not reproduced by the curator.
