---
about: "golangci-lint newer than the v2.14.0 pinned in ci-build.yml reports errcheck findings in daemon/example_test.go that the pin does not"
saw:
  - .github/workflows/ci-build.yml
  - source/daemon/example_test.go
---

`.github/workflows/ci-build.yml` pins golangci-lint v2.14.0. A locally installed v2.16.0 reports three
`errcheck` findings on the `<-runErr` receives in `source/daemon/example_test.go` (around lines
282, 292 and 302) that v2.14.0 does not, on a clean HEAD. Lint a daemon change with the pinned
version, and expect a bump of the pin to fail CI until those receives are handled.
