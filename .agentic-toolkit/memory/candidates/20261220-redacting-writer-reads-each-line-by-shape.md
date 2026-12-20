---
about: "commons/redaction's Writer picks its header pattern per line by shape (valid JSON or text), not by log format, and a line written in pieces fixes its shape from the first piece"
saw:
  - source/commons/redaction/redactor.go
  - source/commons/redaction/writer.go
---

The `Writer` (`source/commons/redaction/writer.go`) also carries raw and subprocess output
(`cli.LogWriterFrom`), which is not in the log format, so a pattern chosen from `--log-format`
leaks: a plain `Set-Cookie: sid="abc"` line under the JSON format stops at the first quote, and a raw
`{"Cookie":"..."}` line under the text format never matches. `shapeOf`
(`source/commons/redaction/redactor.go:40`) reads a whole line as JSON only when it is valid JSON;
everything else is text.

A line written in pieces (an overflow of the buffer cap, or `Flush`) cannot be validated whole, so
`shapeOfStart` (`redactor.go:55`) decides from what is held: JSON only for a whole JSON line or the
start of a JSON document, text otherwise.

Both layers run over the same bytes (the logging handler redacts, then the writer sees the
formatted line), so redaction must be idempotent: `[REDACTED]` is neither a token nor a header name.
This note replaces the one anchored to the removed `cli/core/logging/redact*.go`. See also
[[redaction-flush-runs-on-the-runs-own-goroutine]].
