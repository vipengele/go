---
name: redacting-writer-reads-each-line-by-shape
kind: gotcha
description: commons/redaction's Writer picks its header pattern per line by shape (valid JSON or not), not by --log-format, and a line written in pieces fixes its shape from the first piece.
anchors:
  - path: source/commons/redaction/redactor.go
    blob: ecca7b4d5618
  - path: source/commons/redaction/writer.go
    blob: 16409d25d45b
confidence: verified
---

The redacting writer moved from `source/cli/core/logging/` to `redaction.Writer` (`source/commons/redaction/writer.go`). It also carries raw and subprocess output (`cli.LogWriterFrom`, `source/cli/core/logging.go:202`), which is not in the log format, so a pattern chosen from `--log-format` leaked: a plain `Set-Cookie: sid="abc"` line under the JSON format stopped at the first quote, and a raw `{"Cookie":"..."}` line under the text format never matched. `shapeOf` (`source/commons/redaction/redactor.go:42-48`) reads a whole line as JSON only when it starts with `{` or `[` and `json.Valid`; everything else is text.

A line written in pieces (an overflow of the 64 KiB `maxBuffered`, `writer.go:15`, or `Flush`) cannot be validated whole, so `shapeOfStart` (`redactor.go:57-74`) decides from what is held: JSON only for a whole JSON line or the start of a JSON document (a `json.Decoder` token run that ends in EOF), text otherwise. Deciding from a leading `{` alone leaked `{Cookie: sid="abc"` and Go `%+v` dumps (doc comment `redactor.go:50-56`).

Both layers run over the same bytes (the logging handler redacts, then the writer sees the formatted line), so redaction must be idempotent: `[REDACTED]` is neither a token nor a header name.

Known leaks (stated by an earlier explorer, not re-derived): a key written with escapes inside the quotes, text after a complete JSON document within one line when it arrives in pieces, and a `Flush` that ends between `"Name":` and its value. See also [[redaction-flush-runs-on-the-runs-own-goroutine]].
