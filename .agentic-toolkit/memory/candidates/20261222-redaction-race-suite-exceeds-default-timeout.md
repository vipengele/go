---
about: "go test -race on commons/redaction can take more than go test's default 10 minute timeout on a developer machine; pass -timeout 20m"
saw:
  - source/commons/redaction/writer_test.go
---

The suite in `source/commons/redaction` (its tests include `writer_test.go`) took 645s to 720s with
`-race` on a macOS machine, on the base branch as well as on a branch with more tests.
