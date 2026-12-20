---
name: daemon-lint-pin-hides-example-errcheck
kind: gotcha
description: golangci-lint newer than the pinned v2.14.0 (v2.16.0 seen) reports errcheck on the bare <-runErr receives in daemon/example_test.go, so a local newer lint is noisy and a pin bump will fail CI.
anchors:
  - path: .github/workflows/ci-build.yml
    blob: d3c9dcba2f39
  - path: source/daemon/example_test.go
    blob: c31dc204ac83
confidence: suspect
---

`.github/workflows/ci-build.yml:85` pins golangci-lint `v2.14.0`. An explorer reported that a locally installed v2.16.0 flags three `errcheck` findings on the bare `<-runErr` receives in `source/daemon/example_test.go:283`, `:293` and `:303`, which v2.14.0 does not, on a clean HEAD. The receives exist where stated; the version difference was not re-run by the curator. Lint a daemon change with the pinned version (built with the module's Go, see [[golangci-lint-must-be-built-with-the-module-go]]), and expect a pin bump to fail CI until those receives are handled.
