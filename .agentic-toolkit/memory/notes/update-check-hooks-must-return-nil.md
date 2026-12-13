---
name: update-check-hooks-must-return-nil
kind: gotcha
description: update's post-run check hook must return nil because cli/core turns a PostRun error after a successful run into exit 1; its hooks are spec-typed funcs so update never imports cli/core.
anchors:
  - path: source/update/checkhooks.go
    blob: 09ac2ec6c6ff
  - path: source/cli/core/internal/cobra/cobra.go
    blob: 8df91d1ccf8f
confidence: suspect
---

`runHooked` (`source/cli/core/internal/cobra/cobra.go:261`) runs every PostRun even when the run failed; per the `Config.PostRun` doc (`cobra.go:65-70`) a failed run's error is what is reported and the hooks' errors are ignored, otherwise the first PostRun error becomes a `*HookError` (`cobra.go:79`) and exits 1. So the post hook in `source/update/checkhooks.go` always returns nil. The hook must also call `Finish` before `Notice`, or the CheckWait never improves the notice and a release is announced one interval late. update's hooks are unnamed func types built from `spec` types, assignable to core's named hook types, because depguard forbids update importing `cli/core`. Not re-read against `checkhooks.go` line by line.
