---
about: "telemetry/core reads execctx.Attrs before a span starts so samplers and span processors see them, and skips the read only for a tracenoop.TracerProvider; a recording span re-sets only changed properties at end"
saw:
  - source/telemetry/core/span.go
  - source/telemetry/core/doc.go
---

`startSpan` cannot know before `Start` whether a provider will record, so it reads
`execctx.Attrs` up front and passes the result as a `trace.WithAttributes` option placed before
the caller's opts (`source/telemetry/core/span.go`, `startSpan`). Only a `tracenoop.TracerProvider`
skips the read; an unsampled span from a real provider still pays it once. `finishSpan` re-reads
the properties only when `span.IsRecording()`, and sets only keys the caller did not supply and
whose value differs from the one applied at start, so a caller's attribute or one set by the span's
own code survives an unchanged property.

`execctx.Attrs` builds properties with `slog.Any`, so `int` and `float32` properties arrive as
Int64 and Float64 kinds and are carried; other kinds (unsigned, durations, named string types) are
dropped (`executionAttributes`, `source/telemetry/core/doc.go`).
