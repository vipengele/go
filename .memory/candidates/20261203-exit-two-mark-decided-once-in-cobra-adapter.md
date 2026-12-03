---
about: "A command annotated spec.ExitsTwo exits 2 for Coded(2, err) because internal/cobra's exitsTwo wraps the error in *ExitTwoError after the post-run hooks ran; core's exitCode trusts that mark and never re-checks the code, so the first-CodedError predicate lives in exactly one place"
saw:
  - source/cli/core/internal/cobra/cobra.go
  - source/cli/core/execute.go
  - source/cli/spec/command.go
---

- `exitsTwo` (`source/cli/core/internal/cobra/cobra.go`) is the one predicate: the command's annotations carry `spec.ExitsTwo` and the first `*spec.CodedError` that `errors.As` finds, depth-first, has code 2. `runHooked` applies it to a pre-run hook's error and to the run function's error, after every post-run hook has seen the error unwrapped. A `*HookError` (a post-run failure after a successful run) is never marked, so it exits 1.
- `exitCode` (`source/cli/core/execute.go`) reads `*cobra.ExitTwoError` at rule 2, after `registrableExitCode` (which still refuses 2) and before the registry. It does not check the code again, so on an annotated command `Coded(2, Coded(4, e))` exits 2 and `Coded(4, Coded(2, e))` exits 4: the first `CodedError` decides, and `registrableExitCode` accepts the 4 only when it is the first one found.
- The annotation is per command and never inherited (`ExitsTwo` in `source/cli/spec/command.go`), and a group carrying it does nothing. Failures that do not pass through `runHooked` (a `WithConfig` load failure, an unwrapped pre-run error, an invalid tree) exit 1, and an interrupt exits 130 because rule 1 outranks rule 2, so a hook command that must always block carries `SkipConfig` and wraps what it returns.
