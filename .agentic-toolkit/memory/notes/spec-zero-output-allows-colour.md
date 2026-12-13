---
name: spec-zero-output-allows-colour
kind: gotcha
description: A hand-built spec.Output{} allows colour on both streams because its fields are negative no-colour flags, so tests wanting plain text must use NewOutput with NoColor options.
anchors:
  - path: source/cli/spec/output.go
    blob: c57c2360754d
  - path: source/cli/spec/colour.go
    blob: 091d62125e62
confidence: verified
---

`Output` keeps `noColorStdout`/`noColorStderr` (`output.go:36-37`) and `Color(s)` returns `!o.noColorStdout` for stdout (`:90-93`), so the zero value is coloured, unlike an Output resolved from an Env, whose result depends on `ColorAllowed` (`colour.go:28-34`; `FORCE_COLOR` beats TERM=dumb and a non-terminal stream). Use `NewOutput(OutputOptions{NoColorStdout: true, ...})` in colourless tests. Env is read only through `Env.LookupEnv`, so fake it rather than `t.Setenv`. See [[colour-isterminal-must-be-the-last-rule]].
