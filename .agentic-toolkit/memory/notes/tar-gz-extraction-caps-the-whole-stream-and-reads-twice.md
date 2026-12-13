---
name: tar-gz-extraction-caps-the-whole-stream-and-reads-twice
kind: gotcha
description: tar.gz extraction caps the whole decompressed stream because tar.Reader.Next reads through skipped bodies, reads the archive twice so a rejected archive writes nothing, and checks the gzip magic itself.
anchors:
  - path: source/update/extract_tar.go
    blob: 6dd3de6af209
confidence: verified
---

`tar.Reader.Next` decompresses every earlier body, so a bomb in an entry that is never selected is caught only by a cap on the whole decompressed stream. `budgetReader` (`extract_tar.go:252`) sits between gzip and tar and counts headers and padding too. The limit error can surface wrapped inside `Next`, so `tarGzError` unwraps `*ExtractLimitError` with `errors.As` first (`extract_tar.go:196-198`).

Policy needs every entry seen before any byte is written, so the archive is read twice, scan then copy (`extract_tar.go:23-26`). Each pass has its own budget (`openTarGz`, `:153`).

`gzip.NewReader` reads ten bytes before checking the magic, so `checkGzipMagic` (`:45`) tests the first two bytes itself to return `ErrNotGzip` rather than a truncated-header error.
