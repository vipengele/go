---
name: golangci-lint-must-be-built-with-the-module-go
kind: gotcha
description: A golangci-lint built with an older Go than a project's go directive refuses to lint it, so a local run proves nothing until the pinned v2.14.0 is built with the module's Go.
anchors:
  - path: .github/workflows/ci-build.yml
    blob: b060dab2fe5a
confidence: verified
---

CI pins golangci-lint `v2.14.0` (`.github/workflows/ci-build.yml:92`) and projects name a full patch release in `go.mod` (e.g. `source/daemon/go.mod:3`, `go 1.27.4`). A binary built with an older Go (a cloud image's v2.5.0 on Go 1.25, or `go install` under `GOTOOLCHAIN=auto`, which builds with v2.14.0's own 1.26 toolchain directive) fails with "the Go language version used to build golangci-lint is lower than the targeted Go version". Build it with `GOTOOLCHAIN=go<module version> go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0`.
