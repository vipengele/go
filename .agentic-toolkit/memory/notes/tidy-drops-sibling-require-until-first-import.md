---
name: tidy-drops-sibling-require-until-first-import
kind: gotcha
description: go mod tidy removes a sibling require (and x/mod) that no package imports yet, so the CI tidy gate fails unless the first import lands in the same PR.
anchors:
  - path: .github/workflows/ci-build.yml
    blob: b060dab2fe5a
  - path: source/cli/spec/go.mod
    blob: 6904e3446f86
confidence: verified
---

A project whose `go.mod` carries `require go.vipengele.org/commons v0.0.0` plus a directory `replace`
(ADR-0006) loses the `require` under `go mod tidy` while no package imports the sibling; the `replace`
stays, so tidy exits 0 but leaves a diff. The CI step "go.mod and go.sum are tidy"
(`.github/workflows/ci-build.yml:78-81`) runs `go mod tidy` then `git diff --exit-code -- go.mod go.sum`
and fails on that diff. A scaffold commit that adds the require/replace alone is therefore not tidy:
land the first import in the same pull request (only the PR head is checked).

The same holds for indirect requires: `golang.org/x/mod` appears in a dependent's `go.mod` (with a
`go.sum`) only once something it imports reaches a package importing x/mod, e.g. `cli/spec/version`
(ADR-0010). `source/cli/core/go.mod` has it; `source/update/go.mod` gains it in the commit that first
imports such a package, not before.
