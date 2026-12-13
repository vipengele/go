---
name: cobra-complete-bypasses-runhooked
kind: gotcha
description: Cobra's hidden __complete command is live in every cli/core App and bypasses every hook, so a CompleteFunc sees no config, logger or Invocation and must close over what it needs.
anchors:
  - path: source/cli/core/internal/cobra/cobra.go
    blob: 8df91d1ccf8f
confidence: verified
---

`DisableDefaultCmd = !cfg.Completion` (`source/cli/core/internal/cobra/cobra.go:135`) drops only `completion`; cobra still adds `__complete` and `__completeNoDesc`, whose Run is cobra's own, so `runHooked` is never reached: pre/post-run hooks, the config hook, the logging hook, the update check and the Output resolver are all skipped (comment at `:126-129`). `TestAppCompletesWithoutTheOptionAndRunsNoHook` in `app_test.go:738` pins it.

Flag completion funcs are registered only when `args[0]` is a completion request (`completing`, `:152`), because cobra keeps them in a process-wide map keyed by `*pflag.Flag` that it never clears and `Run` builds new flags per execution.
