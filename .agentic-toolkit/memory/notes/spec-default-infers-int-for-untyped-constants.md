---
name: spec-default-infers-int-for-untyped-constants
kind: gotcha
description: spec.Default(5) on an Int64 or Duration flag infers int, compiles, and is only caught by Command.Validate; write Default(int64(5)) or Default(30*time.Second).
anchors:
  - path: source/cli/spec/flag.go
    blob: 179754f19a0c
confidence: verified
---

`Default[T FlagValue](v T)` (`source/cli/spec/flag.go:121`) stores the option as `any`, and a type mismatch with the flag's `T` sets `defaultErr` (`:190`), which `Command.Validate` reports (`:292-293`) while `FlagOf.Get` ignores the default. An untyped constant is an `int`, so only the explicit conversion works on `Int64Flag` and `DurationFlag`. `clone` (`:211`) copies a slice default on the way in and out, so nothing a caller holds aliases a flag's default.
