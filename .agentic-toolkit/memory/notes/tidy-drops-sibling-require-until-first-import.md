---
name: tidy-drops-sibling-require-until-first-import
kind: gotcha
description: go mod tidy removes a sibling require that no package imports yet, and only the release pipeline checks tidiness, so an unused require passes its own pull request and fails the release.
anchors:
  - path: .github/workflows/toleo-validate.yml
    blob: 9e29d147b32f
  - path: .github/workflows/toleo-build.yml
    blob: 5881f38712df
  - path: .github/workflows/ci-build.yml
    blob: d3c9dcba2f39
  - path: docs/adr/0053-projects-are-released-by-toleo.md
    blob: 03bc5e061b32
confidence: verified
---

`go mod tidy` drops a `require` of a sibling (`go.vipengele.org/...`, at a tag, with no `replace`) while no
package of the project imports it. Land the first import in the pull request that adds the require.

Ordinary CI does not catch a leftover: `ci-build.yml` runs no tidy check, on purpose, because tidy reads
only the project's `go.mod` and would fail on `main` for a dependent using an unreleased sibling change
(`docs/adr/0053-projects-are-released-by-toleo.md:39-40`, `:88-90`). `go mod tidy -diff` runs only in
`.github/workflows/toleo-validate.yml:51` (each planned project of a release pull request) and
`.github/workflows/toleo-build.yml:145` (each project before its tag), so the failure shows up at the
release, not in the pull request that caused it.
