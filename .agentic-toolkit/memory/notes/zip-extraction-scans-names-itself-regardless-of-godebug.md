---
name: zip-extraction-scans-names-itself-regardless-of-godebug
kind: gotcha
description: zip extraction validates every entry itself because zip.ErrInsecurePath only appears under GODEBUG zipinsecurepath=0 and names no entry; an encrypted entry is refused only when selected.
anchors:
  - path: source/update/extract_zip.go
    blob: ed07f1b04ba0
confidence: verified
---

`scanZip` (`extract_zip.go:52-85`) applies `zipEntryCheck` to every entry regardless of GODEBUG. `zip.NewReader` reports `ErrInsecurePath` only under `zipinsecurepath=0` and does not say which entry. When it did report it, that error becomes the cause of the first refusal (`:93-97`). If `NewReader` flagged the archive and no entry was refused, the archive is still rejected with an unnamed `*UnsafeEntryError` (`:74-75`).

An encrypted entry (flag 0x1, `:14`) is rejected only when it is the selected one (`:80`). A test of the GODEBUG mapping uses `t.Setenv`, so it cannot be parallel.
