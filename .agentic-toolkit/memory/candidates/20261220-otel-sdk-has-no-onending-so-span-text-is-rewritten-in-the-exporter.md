---
about: "otel SDK v1.48 SpanProcessor has no OnEnding, so rewriting the error text of every span happens in the span exporter wrapper, not in a processor"
saw:
  - source/telemetry/core/spanredact.go
  - source/telemetry/core/telemetry.go
  - source/telemetry/core/exporter.go
---

`sdktrace.SpanProcessor` in otel v1.48.0 has `OnStart(ReadWriteSpan)` and `OnEnd(ReadOnlySpan)` only, and
`OnEnd` receives an immutable snapshot, so a processor cannot rewrite a status description or an event.
`telemetry/core` therefore applies `WithSpanErrorText` in `spanExporter.ExportSpans` (`telemetry.go`),
which wraps each `ReadOnlySpan` in `redactedSpan` (`spanredact.go`) overriding `Status()` and `Events()`
on copies; the SDK snapshot is shared with every other consumer and is never written. The wrapper
embeds `sdktrace.ReadOnlySpan` because the interface has an unexported method. In-process readers
still see the raw text; only what is exported is redacted.
