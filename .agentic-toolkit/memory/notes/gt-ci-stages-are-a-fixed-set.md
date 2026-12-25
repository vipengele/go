---
name: gt-ci-stages-are-a-fixed-set
kind: gotcha
description: "gt only accepts the ci stages preflight, build, test and end2end and renders ci-orchestration.yml itself, so an extra gating job goes inside a repo-owned ci-*.yml stage."
anchors:
  - path: .gt-repo.yaml
    blob: a659001d56f6
  - path: .github/workflows/ci-orchestration.yml
    blob: ed4017f949e4
  - path: .github/workflows/ci-test.yml
    blob: e25dd9134db7
confidence: suspect
---

`.gt-repo.yaml:81-84` lists `pipeline.ci.stages`: preflight, build and test. An explorer found that adding any other stage name makes `gt repo sync` fail with `unknown stage "..." (accepted: preflight, build, test, end2end)` on gt 2.1.1; `.gt-repo.yaml:18` pins gt 5.2.0, against which the stage list was not checked.

`.github/workflows/ci-orchestration.yml:1` is "Managed by gt", so a job added there by hand is drift, which `gt repo check` verifies (`.gt-repo.yaml:1-2`). The stage files `ci-preflight.yml`, `ci-build.yml` and `ci-test.yml` are repo-owned (`ci-test.yml:1-4`: "this file is yours"), so a new gating job belongs in one of them, as the container-backed `test-supervisor` job does in `ci-test.yml:139`; a failed job there fails the stage `ci-gate` checks (`ci-test.yml:35`). Related: [[changed-projects-select-all-regex]].
