---
name: redacting-writer-reads-each-line-by-shape
kind: gotcha
description: commons/redaction's Writer picks its header pattern per line by shape (valid JSON or not), not by --log-format, and a line written in pieces fixes its shape from the first piece.
anchors:
  - path: source/commons/redaction/redactor.go
    blob: 47aba09c603d
  - path: source/commons/redaction/writer.go
    blob: 9b1b814fe3ac
confidence: verified
---

The redacting writer is `redaction.Writer` (`source/commons/redaction/writer.go:106`). It also carries raw and subprocess output (`cli.LogWriterFrom`, `source/cli/core/logging.go:202`), which is not in the log format, so a pattern chosen from `--log-format` leaks: a plain `Set-Cookie: sid="abc"` line under the JSON format stops at the first quote, and a raw `{"Cookie":"..."}` line under the text format never matches. `shapeOf` (`source/commons/redaction/redactor.go:55-61`) reads a whole line as JSON only when it starts with `{` or `[` and is `json.Valid`; everything else is text.

A line written in pieces (an overflow of the 64 KiB `maxBuffered`, `writer.go:15`, or `Flush`) cannot be validated whole, so the first piece decides (`writer.go:273-275`) through `shapeOfStart` (`redactor.go:70-87`): JSON only for a whole JSON line or an unfinished document that starts with `{` and whose tokens are all well formed, text otherwise, an unfinished `[` included. Deciding from a leading `{` alone leaks `{Cookie: sid="abc"` and Go `%+v` dumps (doc comment `redactor.go:63-69`).

Both layers run over the same bytes (the logging handler redacts, then the writer sees the formatted line), so redaction must be idempotent (doc comment `redactor.go:107-110`).

Known leaks (stated by an earlier explorer, not re-derived): a key written with escapes inside the quotes, text after a complete JSON document within one line when it arrives in pieces, and a `Flush` that ends between `"Name":` and its value. See also [[redaction-flush-runs-on-the-runs-own-goroutine]].
