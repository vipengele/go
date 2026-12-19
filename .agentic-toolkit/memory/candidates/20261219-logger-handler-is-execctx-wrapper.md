---
about: "A Logger's Handler() is an execctxHandler wrapping the redacting handler, so a type switch on *redactingHandler no longer sees it, and execctxAdded in the context stops a nested Logger adding the attributes twice"
saw:
  - source/commons/logging/execctx.go
  - source/commons/logging/redact.go
  - source/commons/logging/logging.go
---

`build` in `source/commons/logging/logging.go` returns `slog.New(newExecctxHandler(h))`, so
`Logger.Handler()` is the outermost `execctxHandler`, not the `*redactingHandler`. It adds
`execctx.Attrs(ctx)` to each record before redaction, so the attributes are redacted by the same
rules and reach every downstream handler.

`execctxHandler.Handle` puts the key `execctxAdded` in the context it hands on. An inner Logger
handler, reached through `Default()` over a Logger installed as the slog default or as a
downstream of another Logger, finds the mark and adds nothing, so a record carries the attributes
once (`source/commons/logging/execctx_test.go`).

`defaultFormat` in `source/commons/logging/redact.go` switches on `*redactingHandler`, so a Logger
installed as the slog default reads as `FormatText`. Nothing depends on it while `Default()` uses
the zero `Redaction`; if `Default()` gains redaction rules, `defaultFormat` must look through
`execctxHandler`.
