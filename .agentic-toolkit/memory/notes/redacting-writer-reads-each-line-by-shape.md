---
name: redacting-writer-reads-each-line-by-shape
kind: gotcha
description: The cli/core RedactingWriter picks its header pattern per line by shape (valid JSON or not), not by --log-format, and a line written in pieces fixes its shape from the first piece.
anchors:
  - path: source/cli/core/logging/redact.go
    blob: a2d59311d206
  - path: source/cli/core/logging/redact_writer.go
    blob: 4f1d1b91579e
confidence: verified
---

The writer also carries raw and subprocess output (`cli.LogWriterFrom`), which is not in the log format, so a pattern chosen from `--log-format` leaked: a plain `Set-Cookie: sid="abc"` line under the JSON format stopped at the first quote, and a raw `{"Cookie":"..."}` line under the text format never matched. `shapeOf` (`source/cli/core/logging/redact.go:80`) reads a whole line as JSON only when it starts with `{` or `[` and `json.Valid`; everything else is text.

A line written in pieces (a 64 KiB overflow, or `Flush`) cannot be validated whole, so `shapeOfStart` (`redact.go:95`) decides from what is held: JSON only for a whole JSON line or the start of a JSON document (a `json.Decoder` token run that ends in EOF), text otherwise. Deciding from a leading `{` alone leaked `{Cookie: sid="abc"` and Go `%+v` dumps (comment at `redact.go:88-94`).

Both layers run over the same bytes (the handler redacts, then the writer sees the formatted line), so redaction must be idempotent: `[REDACTED]` is neither a token nor a header name.

Known leaks (stated by the explorer, not re-derived): a key written with escapes inside the quotes, text after a complete JSON document within one line when it arrives in pieces, and a `Flush` that ends between `"Name":` and its value. See also [[redaction-flush-runs-on-the-runs-own-goroutine]].
