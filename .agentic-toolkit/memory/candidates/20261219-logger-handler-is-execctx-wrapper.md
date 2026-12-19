---
about: "A Logger's Handler() returns an execctxHandler wrapping the redacting handler; defaultFormat in redact.go falls back to FormatText when the slog default is that wrapper; execctxAdded holds the identity of the enriched record so a nested Logger handler adds the attributes once per forwarded record"
saw:
  - source/commons/logging/execctx.go
  - source/commons/logging/redact.go
  - source/commons/logging/logging.go
---

`build` in `source/commons/logging/logging.go` returns `slog.New(newExecctxHandler(h))`, so
`Logger.Handler()` is the outermost `execctxHandler`, wrapping the `*redactingHandler`. It adds
`execctx.Attrs(ctx)` to each record before redaction, so the attributes are redacted by the same
rules and reach every downstream handler.

`execctxHandler.Handle` puts `execctxAdded` in the context it hands on. Its value is a `recordID`
(time, level and PC; the message is left out because the redacting handler rewrites it). An inner
Logger handler, reached through `Default()` over a Logger installed as the slog default or as a
downstream of another Logger, skips enrichment only for that same record. A fresh record written
with the same ctx is enriched (`source/commons/logging/execctx_test.go`).

`defaultFormat` in `source/commons/logging/redact.go` switches on `*redactingHandler`, so when the
slog default is a Logger's handler the wrapper falls to the default case and it returns
`FormatText`. Nothing depends on it while `Default()` uses the zero `Redaction`; if `Default()`
gains redaction rules, `defaultFormat` must look through `execctxHandler`.
