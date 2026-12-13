---
name: selfupdate-runner-cycle-timeout-is-a-cause
kind: gotcha
description: In a timed-out selfupdate cycle ctx.Err() is Canceled and only context.Cause is DeadlineExceeded; Runner.Reload never errs; the runner's clock option is WithRunnerClock, not WithClock.
anchors:
  - path: source/daemon/selfupdate/runner.go
    blob: 16996beabaf3
  - path: source/daemon/selfupdate/cycle.go
    blob: 819978f31b61
  - path: source/daemon/selfupdate/options.go
    blob: f1179b45b2de
confidence: verified
---

- The per-cycle timeout is a clock timer that calls `cancel(context.DeadlineExceeded)` on a
  `context.WithCancelCause` context (`runner.go:334-335`), and the runner tells a timeout from Stop with
  `errors.Is(context.Cause(ctx), context.DeadlineExceeded)` (`runner.go:341`). Inside the cycle
  `ctx.Err()` is therefore `context.Canceled`; code that checks `errors.Is(ctx.Err(),
  context.DeadlineExceeded)` never sees a timeout. See also [[timeout-policy-decides-by-cause-not-err]].
- `Runner.Reload` always returns nil (`cycle.go:141-144`) and `runner.reload` logs and keeps the old
  interval when the new one is invalid (`runner.go:264-284`). That matters because a Reload error ends
  the whole daemon run, see [[daemon-reload-round-rejects-on-load-and-dies-on-reload]].
- The runner's clock option is `WithRunnerClock` (`options.go:113`); `WithClock` (`options.go:23`) is the
  Machine's `Option` and is a different type, so passing one where the other is expected does not compile.
