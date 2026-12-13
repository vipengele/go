---
name: daemon-runner-stop-before-start-is-a-clean-cancellation
kind: rationale
description: A Func or HTTP runner whose Stop ran before its Start returns an error wrapping context.Canceled, not already-started, so a cancelled start phase still ends Run with nil.
anchors:
  - path: source/daemon/func.go
    blob: be9481efaaa3
  - path: source/daemon/http.go
    blob: fb2f84856fe1
  - path: source/daemon/supervisor.go
    blob: 53be86de562e
confidence: verified
---

The supervisor stops a runner when the start context ends without waiting for that runner's `Start` to return, so `Stop` can take the runner's lock before `Start` does. `Start` then finds the runner stopped and returns `stoppedBeforeStart(name)` (`func.go:98`, `http.go:175`), an error wrapping `context.Canceled`. The supervisor drops context errors in the start phase via `isContextErr` (`supervisor.go:517`, `:556`), so a clean cancellation is not a start failure. Returning a plain already-started error here would be reported as one.

A real second `Start` still returns `errFuncStarted` (`func.go:93-94`). Only the first `Start` sets `claimed` (`func.go:96`, `http.go:173`).
