---
name: colour-isterminal-must-be-the-last-rule
kind: invariant
description: spec.ColorAllowed calls Env.IsTerminal only when no earlier rule decides, because a nil Env.Terminal panics for any file-like stream.
anchors:
  - path: source/cli/spec/colour.go
    blob: 091d62125e62
  - path: source/cli/spec/stream.go
    blob: aac142b020d9
confidence: verified
---

`ColorAllowed` is first-match: `--no-color`, `NO_COLOR`/`<PREFIX>_NO_COLOR`, `FORCE_COLOR` (non-empty, not "0", beats a non-terminal stream and `TERM=dumb`, `source/cli/spec/colour.go:28`), `TERM=dumb` (`:31`), then `env.IsTerminal(s)` (`:34`); the doc comment at `:13` states the contract. `cli/spec` imports no `os`, so `(*Env).IsTerminal` with a nil `Env.Terminal` panics for a stream with an `Fd()` method (`source/cli/spec/stream.go`). Computing `isTTY` up front would panic for `NO_COLOR=1` on a file stream whenever the Env was not built by cli/core, which fills a nil `Terminal` on its resolved copy in `executeArgs`.

An empty variable counts as unset, and env is read only through `Env.LookupEnv`, so tests fake it instead of using `t.Setenv`.
