---
name: gt-ci-stages-are-a-fixed-set
kind: gotcha
description: gt only accepts the ci stages preflight, build, test and end2end and renders ci-orchestration.yml itself, so an extra gating job goes inside a repo-owned ci-*.yml stage.
anchors:
  - path: .gt-repo.yaml
    blob: 7e831ec96f09
  - path: .github/workflows/ci-orchestration.yml
    blob: 714aa96d106f
  - path: .github/workflows/ci-test.yml
    blob: 5a07ed18e0cd
confidence: suspect
---

`.gt-repo.yaml:57` lists `pipeline.ci.stages`; the explorer found that adding a stage such as `release-selftest` makes `gt repo sync` fail with `unknown stage "release-selftest" (accepted: preflight, build, test, end2end)` on gt 2.1.1 (not re-run by the curator).

`.github/workflows/ci-orchestration.yml:1` is "Managed by gt"; hand edits are reported as drift by the `governance` job (`gt repo check`). The stage files `ci-preflight.yml`, `ci-build.yml` and `ci-test.yml` are repo-owned (`ci-test.yml:1-4`: "this file is yours"), so a new gating job belongs in one of them, as `release-selftest` does in `ci-test.yml:43`. Related: [[changed-projects-select-all-regex]].
