---
name: daemon-gochecknoglobals-covers-test-files
kind: gotcha
description: daemon's gochecknoglobals also flags package-level vars in _test.go files, so shared test tables are functions or locals.
anchors:
  - path: source/daemon/.golangci.yml
    blob: 4017b2da3f36
  - path: source/daemon/service/state_test.go
    blob: 67b4ad467696
confidence: verified
---

`source/daemon/.golangci.yml:6` enables `gochecknoglobals` with no exclusion for tests, so a package-level `var allStates = []struct{...}` is reported. The shared table is the function `allStates()` (`source/daemon/service/state_test.go:9`). The same rule is why `State` names go through `switch` statements and `Config` validation uses rune checks rather than package-level tables or regexps. Only sentinel errors are package-level vars. `gocritic` is not in `default: standard`, so identical `switch` branches pass lint.
