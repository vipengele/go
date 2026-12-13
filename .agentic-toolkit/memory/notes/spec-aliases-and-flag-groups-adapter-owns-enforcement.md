---
name: spec-aliases-and-flag-groups-adapter-owns-enforcement
kind: rationale
description: spec.Validate owns the static alias and flag-group rules while the cobra adapter enforces groups itself in RunE (not cobra's MarkFlags*), and cobra never offers aliases as completion candidates.
anchors:
  - path: source/cli/spec/command.go
    blob: 29bec19f224a
  - path: source/cli/spec/flaggroup.go
    blob: 264a940b8d67
  - path: source/cli/core/internal/cobra/cobra.go
    blob: 8df91d1ccf8f
  - path: source/cli/core/execute.go
    blob: 079951bfbbeb
confidence: verified
---

- Aliases: `validateAliases` (`source/cli/spec/command.go:271`) checks one command's own aliases; sibling
  collisions (name vs alias, alias vs alias) are reported by the parent through its `claimed` map
  (`command.go:224-249`). cli/core's `completionAliasError` (`source/cli/core/execute.go:222`, joined with
  `root.Validate()` at `:247`) additionally rejects a root-child alias "completion" when completion is on.
- Cobra dispatches by alias and prints an "Aliases:" help line, but `__complete` offers only command names as
  candidates; this is pinned in `source/cli/core/execute_test.go` (alias tests around `:1707-1786`).
- Flag groups: the zero `FlagGroupKind` is invalid on purpose (`source/cli/spec/flaggroup.go:16`, kinds start at
  `iota + 1`). `validateFlagGroups` (`flaggroup.go:48`) checks names against the flag scope (own plus inherited).
- Enforcement is `checkGroups(cmd.Flags(), groups)` (`source/cli/core/internal/cobra/cobra.go:241`, defined at
  `:449`) in the RunE, not cobra's `MarkFlagsMutuallyExclusive` / `MarkFlagsRequiredTogether`, which were rejected
  for wording, exit code and ordering relative to the pre-run hooks. A violation is a `*UsageError` (exit 2).
