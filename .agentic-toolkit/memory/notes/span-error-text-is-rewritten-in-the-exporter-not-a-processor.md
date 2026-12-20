---
name: span-error-text-is-rewritten-in-the-exporter-not-a-processor
kind: rationale
description: otel SDK v1.48 SpanProcessor has only OnStart/OnEnd(ReadOnlySpan) and no OnEnding, so telemetry/core rewrites span error text in its exporter wrapper; in-process processors still see raw text.
anchors:
  - path: source/telemetry/core/spanredact.go
    blob: 46a602ae1720
  - path: source/telemetry/core/telemetry.go
    blob: d510c79bc597
  - path: source/telemetry/core/exporter.go
    blob: f671bf6200c3
  - path: source/telemetry/core/go.mod
    blob: bf90d7e62971
confidence: verified
---

`sdktrace.SpanProcessor` in `go.opentelemetry.io/otel/sdk v1.48.0` (`source/telemetry/core/go.mod:18`) has `OnStart(ReadWriteSpan)` and `OnEnd(ReadOnlySpan)` only — no `OnEnding` exists anywhere in the SDK's `trace` package — and `OnEnd` gets an immutable snapshot, so a processor cannot rewrite a status description or an event. `WithSpanErrorText` (`source/telemetry/core/exporter.go:78-93`) is therefore applied in `spanExporter.ExportSpans` (`source/telemetry/core/telemetry.go:349`), which wraps each `ReadOnlySpan` in `redactedSpan` (`source/telemetry/core/spanredact.go:13-27`) overriding `Status()` and `Events()` on copies (`spanredact.go:31-74`). The SDK snapshot is shared with every other processor and is never written. The wrapper embeds `sdktrace.ReadOnlySpan` because that interface has an unexported method and cannot be implemented otherwise.

Consequence: in-process span processors and readers still see raw error text; only what is exported is redacted. `exception.stacktrace` is not rewritten. Revisit if a later SDK adds an `OnEnding` hook. `telemetry.Span` itself records raw `err.Error()` as status and exception (`source/telemetry/core/span.go:189-192`), which is why sources such as `postgres/telemetry` strip error text before recording (doc comment `source/postgres/telemetry/tracer.go:35-40`).
