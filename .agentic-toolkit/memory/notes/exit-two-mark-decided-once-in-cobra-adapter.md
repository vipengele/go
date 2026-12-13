---
name: exit-two-mark-decided-once-in-cobra-adapter
kind: invariant
description: A command annotated spec.ExitsTwo exits 2 for Coded(2, err) because the cobra adapter's exitsTwo wraps the error in *ExitTwoError, and core's exitCode trusts that mark, so the first-CodedError predicate lives in one place.
anchors:
  - path: source/cli/core/internal/cobra/cobra.go
    blob: 8df91d1ccf8f
  - path: source/cli/core/execute.go
    blob: 079951bfbbeb
  - path: source/cli/spec/command.go
    blob: 29bec19f224a
confidence: verified
---

- `exitsTwo` (`source/cli/core/internal/cobra/cobra.go:289`) is the one predicate: the command carries
  `spec.ExitsTwo` and the first `*spec.CodedError` that `errors.As` finds has code 2; only then is the error
  wrapped in `*ExitTwoError` (`:297`). Any other error is returned unchanged.
- `exitCode` (`source/cli/core/execute.go:318-332`) first honours a registrable code from the first `CodedError`
  (which refuses 2), then maps `*cobra.ExitTwoError` to `ExitUsage` without re-checking the code. So on an
  annotated command `Coded(4, Coded(2, e))` exits 4: the first `CodedError` decides.
- The annotation key is `ExitsTwo` (`source/cli/spec/command.go:77`). Per the explorer it is per command and never
  inherited, and failures that do not pass through `runHooked` (`cobra.go:261`), such as a config load failure,
  exit 1.
