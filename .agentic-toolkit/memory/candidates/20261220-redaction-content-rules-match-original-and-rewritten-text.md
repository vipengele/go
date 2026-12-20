---
about: "redaction pattern Rules match both the original line and the line with earlier Rules' markers in place, because a \\b-bounded pattern sees a boundary only next to a marker; the writer's overflow cuts must use the same spans"
saw:
  - source/commons/redaction/redactor.go
  - source/commons/redaction/writer.go
  - source/commons/redaction/rules.go
---

`contentSpans` (`source/commons/redaction/redactor.go`) runs every prefix and pattern Rule over the
text the key step left and claims, in Rule order, only the bytes no earlier Rule or marker holds, so
no byte of any Rule's match survives. A pattern Rule is matched twice, on the original text and on
the text with the earlier Rules' spans replaced by their markers (`replacedMatches`), and the two
match sets are unioned. Matching only the original misses a `\b`-bounded pattern that has a boundary
only beside a marker: Payment's `cardPattern` (`source/commons/redaction/rules.go`) on
`foo4111111111111111` after a `foo` Rule leaks the card, and redacting the output again then
changes it (idempotence breaks). A prefix Rule needs no second pass: its token already runs across
markers.

`Writer.contentMatches` (`source/commons/redaction/writer.go`) must cut overflow pieces at exactly
these spans. It rebuilds the text as `lineFrom` does (`jsonValues`, then `replaceKeys`) and maps the
spans back to the buffer through `offsetMap`/`mapSpans`, so a change to the key step in `lineFrom`
has to be mirrored there (`TestRedactingWriterOverflowCutsAtLineRedactionSpans`).

Claiming one match at a time with a re-sort per call is quadratic; each Rule's matches are merged
into the claimed spans in one sweep (`BenchmarkContentSpans`).
