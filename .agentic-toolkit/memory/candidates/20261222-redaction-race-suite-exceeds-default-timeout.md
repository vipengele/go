---
about: "go test -race on commons/redaction can take more than go test's default 10 minute timeout on a developer machine; pass -timeout 20m"
saw:
  - source/commons/redaction/writer_test.go
---

On a macOS developer machine, `go test -race ./redaction` run from `source/commons` takes about 11 to
12 minutes (645s to 720s measured), over go test's default 10 minute timeout. Pass `-timeout 20m`.
The suite includes `writer_test.go`.
