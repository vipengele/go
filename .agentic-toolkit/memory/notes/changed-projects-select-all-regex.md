---
name: changed-projects-select-all-regex
kind: gotcha
description: changed-projects selects every project only for ci-<letters>, release, auto-release, release-selftest workflows, actions/, scripts/release/ and .lydite/; any other shared file selects nothing.
anchors:
  - path: .github/actions/changed-projects/action.yml
    blob: fb9311452520
confidence: verified
---

The only "shared CI changed, select all" rule is the regex at `.github/actions/changed-projects/action.yml:100`: `^(\.github/(workflows/(ci-[a-z]+|release|auto-release|release-selftest)\.yml|actions/|scripts/release/)|\.lydite/)`. `release\.yml` is anchored, so `release-tool*.yml` is not select-all: `action.yml:118-122` maps those to the `update` project alone. A workflow named `ci-<letters>.yml` matches, including `ci-tools.yml` (which only checks `tools/vanity-worker`), so editing it builds and tests every Go project; `deploy-*.yml` matches nothing and selects nothing. A stage file with a digit or hyphen in its name (`ci-e2e2.yml`) does not match.

Everything else is per project: `owner($path)` (`:110-112`) gives a `source/` file to the project whose identifier is the longest prefix at a `/` boundary, then `go.vipengele.org/<path>` requires (`:124-135`) add dependents. So edits to `go.work`, `.gt-repo.yaml`, `gt-*.yml` or `tools/` select nothing and the gate passes without exercising them. Widen the regex when adding such a file.

A select-all change also runs the test stage, where `ci-test.yml` calls `release-selftest.yml` (`ci-test.yml:24-25`, job at `:43`); a docs-only change selects no project and skips the stage.

Related fallback: with no usable base commit (shallow checkout, missing base) every project is selected (`action.yml:91-94`), which hides a missing `fetch-depth: 0` (set in `ci-preflight.yml:37`, `ci-build.yml:50`, `ci-test.yml:58`).
