---
name: package-main-coverage-reexecs-with-gocoverdir
kind: rationale
description: A package main reaches lydite's patch coverage by a test that re-executes the test binary as main with the parent's -test.gocoverdir, because os.Exit cannot run in-process.
anchors:
  - path: source/daemon/servicetest/driver/main.go
    blob: 5ceb727082b5
  - path: source/daemon/servicetest/driver/main_test.go
    blob: 8514d4d38379
  - path: source/daemon/servicetest/podman_test.go
    blob: 070fb24b256f
confidence: verified
---

`func main` of `servicetest/driver` (`main.go:38`) ends in `os.Exit`, which a test cannot call in-process.
`main_test.go` covers it by re-executing the test binary as `main` and passing the parent's
`-test.gocoverdir`, read through `flag.Lookup("test.gocoverdir")` (`main_test.go:201-203`), so the child's
counters land in the parent's `-coverprofile`.

Stand-in programs found through PATH in the servicetest tests need the `.exe` suffix on Windows or
`exec.LookPath` fails (`podman_test.go:245-248`).
