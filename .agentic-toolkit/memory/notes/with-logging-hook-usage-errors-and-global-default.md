---
name: with-logging-hook-usage-errors-and-global-default
kind: gotcha
description: WithLogging's pre-run hook reports flag misuse as the internal *cobra.UsageError, not spec.UsageError, and logging.Setup installs the process-wide slog default, so overlapping executions share the last logger.
anchors:
  - path: source/cli/core/logging.go
    blob: 08de388274f2
  - path: source/cli/core/logging/logging.go
    blob: 38643b17d71f
  - path: source/cli/core/execute.go
    blob: 079951bfbbeb
confidence: verified
---

`spec.UsageError{Question, Flag}` is for a run function that needs a prompt; its text is "<Question> requires interactive input", so returning it for a bad `--log-format` would print a wrong sentence. The hook therefore returns `&cobra.UsageError{Path, Err}` (`source/cli/core/logging.go:123`), and `exitCode` maps both types to `ExitUsage` (`execute.go:330-337`). `TestWithLoggingUsageErrors` (`logging_test.go:184`) pins it.

`logging.Setup` calls `slog.SetDefault` (`source/cli/core/logging/logging.go:77`). Executions that overlap in one process share the logger installed last, whose writer is that execution's `Env.Stderr`; `cli.LoggerFrom(ctx)` is the per-execution handle. Tests that execute a `WithLogging` App or call `Setup` must not use `t.Parallel` and must restore `slog.Default()` in `t.Cleanup` (as `logging/example_test.go:15` and `logging_test.go:23` do).

`loggingProblem` runs at the top of `ExecuteArgs` (`app.go:271`, joined with config and paths problems), so a missing `WithVerbose`/`WithQuiet` is reported with the other option problems before the tree is validated.
