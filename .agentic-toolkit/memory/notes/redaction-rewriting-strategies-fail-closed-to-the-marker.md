---
name: redaction-rewriting-strategies-fail-closed-to-the-marker
kind: invariant
description: A Mask or Partial redaction Strategy is applied only where the claimed span is exactly the secret; every other case writes the Rule's marker, because Partial keeps runes of whatever span it is given.
anchors:
  - path: source/commons/redaction/redactor.go
    blob: 32bb2d73241c
  - path: source/commons/redaction/writer.go
    blob: ad6274a6adba
  - path: source/commons/redaction/strategy.go
    blob: fb6bee8dc5d8
confidence: verified
---

`Partial` keeps `floor(0.3n)` of the runes of the whole claimed span
(`source/commons/redaction/strategy.go:45`), so a span longer than the secret can keep secret runes.
The guards, all in `source/commons/redaction/redactor.go` unless named, each close a separate leak:

- **Header values.** A text header value runs to the end of the line (`:386`), so `replaceKeysChecked`
  rewrites it only when it is one `starredChars` token (`:735-738`). `Authorization: Bearer <token>`
  takes the marker.
- **Key values holding a token.** `keyText` checks content Rules on the original text as well as the
  rewritten text (`:456-462`): a token at the end of a longer value keeps its tail while its prefix is
  starred, so the rewritten text alone matches no Rule.
- **Overlapping Rules.** `markOverlapped` (`:1011-1029`) gives a rewritten span its marker when another
  Rule's extent overlaps it, since `claim` lets the earlier Rule keep those bytes.
- **Cut values.** Every piece of a line the Writer splits goes through `pieceFrom` (`:569`, called at
  `source/commons/redaction/writer.go:205` and `:234`), which writes markers only.

Output must also redact to itself. A rewriting prefix Rule therefore reads tokens with `starredChars`,
which adds `*` (`:23-30`), and `lineFrom` redacts its output again and falls back to an all-marker pass
when that changes anything (`:556-564`). See also [[redacting-writer-reads-each-line-by-shape]].
