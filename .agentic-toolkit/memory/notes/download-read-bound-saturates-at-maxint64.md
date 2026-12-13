---
name: download-read-bound-saturates-at-maxint64
kind: gotcha
description: Config.MaxDownloadBytes may be math.MaxInt64, so the limit+1 read bound must saturate or it overflows negative and reads nothing.
anchors:
  - path: source/update/download.go
    blob: b309173176dd
  - path: source/update/github.go
    blob: f5897b81e3ce
confidence: verified
---

`Validate` accepts any non-negative `MaxDownloadBytes` (`config.go:250`), so `math.MaxInt64` is a valid "no cap". A read bound written `limit+1` overflows to a negative number there and `io.LimitReader` reads nothing, which would show up as a checksum mismatch on an empty file. `readBound` (`download.go:266`) saturates, and the download uses it at `download.go:227`.

`readLimited` in `github.go:629` also adds 1 and is safe only because its callers pass small constants. Do not feed it a configurable limit.

A test that stalls the archive request with a short `DownloadTimeout` can see the deadline expire during the earlier checksums request, because `Download` requests the checksums file first; the tests use a generous archive budget for that reason.
