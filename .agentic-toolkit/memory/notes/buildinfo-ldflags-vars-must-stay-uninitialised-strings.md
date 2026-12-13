---
name: buildinfo-ldflags-vars-must-stay-uninitialised-strings
kind: gotcha
description: buildinfo's -X targets version, commit and date only work while they stay uninitialised package-level strings; the linker silently ignores the flag otherwise, and the test builds an explicit testdata path because ./... skips it.
anchors:
  - path: source/cli/core/buildinfo/buildinfo.go
    blob: cb10dd1b930c
  - path: source/cli/core/buildinfo/ldflags_test.go
    blob: 36a819e6083b
confidence: verified
---

`-X go.vipengele.org/cli/core/buildinfo.version=...` (variable at `buildinfo.go:14`, with a `nolint:gochecknoglobals`) is ignored without error if the variable is renamed, gets a non-constant initialiser, or is unreferenced. `ldflags_test.go` guards it by building `./buildinfo/testdata/ldflagsmain` (`:30`) with `-buildvcs=false`; it fails, not skips, when `go` is missing from PATH (`:16`) and skips only under `testing.Short()` (`:75`, `:103`). `go vet`, `go build` and golangci-lint on `./...` skip `testdata`; `gofmt -l .` does not.
