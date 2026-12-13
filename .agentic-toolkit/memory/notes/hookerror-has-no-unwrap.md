---
name: hookerror-has-no-unwrap
kind: gotcha
description: A post-run hook's error is wrapped in cobra.HookError, which has no Unwrap on purpose, so a Coded, registered or Reported error inside it is opaque to the exit-code rules and exits 1.
anchors:
  - path: source/cli/core/internal/cobra/cobra.go
    blob: 8df91d1ccf8f
  - path: source/cli/core/execute.go
    blob: 079951bfbbeb
confidence: verified
---

`HookError` (`source/cli/core/internal/cobra/cobra.go:82`) deliberately lacks `Unwrap` (comment at `:79-81`: a hook's error must never be a problem of the command line). `exitCode` and `report` (`source/cli/core/execute.go:300-338`) use `errors.As`, so a `spec.Coded` or reported error returned by a PostRun hook cannot be found and the exit is 1. Rule 1 (`execute.go:306`) tests the run's own context, so an interrupt-cancelled run and a cancelled parent both yield a silent `ExitInterrupted`.
