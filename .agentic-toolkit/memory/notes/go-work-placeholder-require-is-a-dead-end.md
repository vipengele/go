---
name: go-work-placeholder-require-is-a-dead-end
kind: dead-end
description: A placeholder require for an unreleased sibling builds only in workspace mode; tidy and GOWORK=off fail, so siblings use a require plus a version-less directory replace.
anchors:
  - path: go.work
    blob: 0d3ab1b758a9
  - path: .github/workflows/ci-build.yml
    blob: b060dab2fe5a
  - path: .github/actions/changed-projects/action.yml
    blob: fb9311452520
confidence: suspect
---

Scratch experiment (not re-run by the curator): with `go.work` active, a dependent builds with a `require` at an unreleased version, or with no require at all, but `go mod tidy` ignores `go.work` and fails with a 404 from go.vipengele.org, and `GOWORK=off go build` fails on a missing go.sum entry. A `v9.9.9` placeholder is a parse error. Only `replace go.vipengele.org/x => ../x` satisfies both modes with tidy unchanged, which is why ADR-0006 chose it; CI sets `GOWORK: "off"` (`ci-build.yml:39`). A replace left in a published go.mod is ignored by consumers.

Keep the `require` line even though workspace mode tolerates dropping it: `changed-projects` builds dependency edges from go.mod requires only (`action.yml:124`), so without the line the dependent is not selected when the library changes. Related: [[tidy-drops-sibling-require-until-first-import]].
