---
name: changed-projects-select-all-regex
kind: gotcha
description: changed-projects selects every project only for ci-<letters>.yml, toleo*.yml, .github/actions/, .lydite/, go.work, go.work.sum and .toleo.yaml; any other shared file selects nothing.
anchors:
  - path: .github/actions/changed-projects/detect.sh
    blob: dd5135cc373b
  - path: .github/actions/changed-projects/action.yml
    blob: c0bb389dcfb8
confidence: verified
---

The only "shared CI changed, select all" rule is the regex at `.github/actions/changed-projects/detect.sh:33` (`action.yml:59` only runs the script): `^(\.github/(workflows/(ci-[a-z]+|toleo[a-z-]*)\.yml|actions/)|\.lydite/|go\.work(\.sum)?$|\.toleo\.yaml$)`. A stage file with a digit or hyphen after `ci-` (`ci-e2e2.yml`) does not match.

`release-tool*.yml` is not select-all: `detect.sh:53-55` adds the `update` project alone, and its dependents follow through the closure.

Everything else is per project: `owner($path)` (`detect.sh:43-45`) gives a `source/` file to the project whose identifier is the longest prefix at a `/` boundary, then `go.vipengele.org/<path>` requires (`:60-79`) add dependents. So edits to `.gt-repo.yaml`, `gt-*.yml`, `.github/scripts/` or `docs/` select nothing and the gate passes without exercising any project. Widen the regex when adding a file every project's CI depends on.

Related fallback: with no usable base commit (shallow checkout, missing base) every project is selected (`detect.sh:24-28`), which hides a missing `fetch-depth: 0` (set in `ci-preflight.yml:37`, `ci-build.yml:45`, `ci-test.yml:55`).
