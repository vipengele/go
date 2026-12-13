---
name: errrender-splits-layers-by-suffix-strip
kind: gotcha
description: "errrender splits an error chain into rows by stripping ': '+child from the parent text, prints a node whole when that fails, and checks *cobra.UsageError first because its text already embeds its child."
anchors:
  - path: source/cli/core/internal/errrender/render.go
    blob: 8f6f29360dc0
  - path: source/cli/core/execute_test.go
    blob: 140617d36935
confidence: verified
---

`chain` (`source/cli/core/internal/errrender/render.go:101`) takes a typed renderer first, then `*cobra.UsageError` and prints it whole (`:107`); otherwise a one-child node is split with `strings.TrimSuffix(msg, suffix)` (`:176`), and a message not ending in `": "+child` is printed whole and not descended. Without the UsageError special case every usage error would become a tree. Golden rendering tests read the `-update` flag with `flag.Lookup` (`source/cli/core/render_golden_test.go:27`) because it is registered by `flag.Bool` in `TestMain` (`execute_test.go:829`); a package-level `var` would trip `gochecknoglobals`.
