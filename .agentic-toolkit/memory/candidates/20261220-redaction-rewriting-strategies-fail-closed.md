---
about: "A rewriting (Mask/Partial) redaction Strategy is only safe where the claimed span is exactly the secret; everywhere else the Redactor writes the typed marker"
saw:
  - source/commons/redaction/redactor.go
  - source/commons/redaction/writer.go
---

`Partial` keeps `floor(0.3n)` runes of the whole span a Finder claimed, so any span longer than the
secret leaks it. The Redactor therefore applies a Mask/Partial Strategy only when it can prove the
span is the secret, and writes the Rule's typed marker otherwise:

- A text-shape header value runs to the end of the line (`textHeader` value `[^\r\n]*`,
  `source/commons/redaction/redactor.go`), so `replaceKeys` rewrites it only when the trimmed value is
  one `starredChars` token; `Authorization: Bearer <token>` takes the marker.
- A rewritten value is also checked against the content Rules on its original text (`keyText`),
  because Partial keeps the tail of a token that sits at the end of a longer value, and the
  rewritten text then matches no Rule.
- `markOverlapped` (same file) swaps a rewritten span for its marker when another Rule's match
  overlaps it, since `claim` otherwise lets the earlier Rule keep bytes a later Marker Rule targets.
- A value cut across Writer pieces takes the marker (`pieceFrom` in
  `source/commons/redaction/writer.go`), as no piece holds the whole value.

A rewriting prefix Rule reads its token with `starredChars` (`suffixChars` plus `*`) so the second
pass reads its own output whole; `lineFrom` redacts the output again and falls back to an all-marker
pass when that changes anything.
