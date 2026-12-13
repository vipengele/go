---
name: lydite-component-name-forbids-slash
kind: gotcha
description: lydite rejects a component name containing '/' at config load, so a nested project's component is named with '-' and keeps its real path in dir.
anchors:
  - path: .lydite/components.yml
    blob: ddf50b7b9f27
confidence: verified
---

`name:` in `.lydite/components.yml` is a `--component` value, a CI matrix job name and an artifact name,
so lydite only allows letters, digits, `.`, `_` and `-` and fails every subcommand at load otherwise
(reported by an earlier session; the entries follow it). Nested projects are named in kebab form with the
real path in `dir:`: `cli-core` → `source/cli/core`, `cli-spec` → `source/cli/spec`, `examples-greet` →
`source/examples/greet` (`.lydite/components.yml:31-72`).
