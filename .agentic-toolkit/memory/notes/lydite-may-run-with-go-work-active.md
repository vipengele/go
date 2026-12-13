---
name: lydite-may-run-with-go-work-active
kind: gotcha
description: lydite 0.4.1 test and scan do not set GOWORK=off locally, so a sibling required without a replace resolves from the working tree; what CI's reusable lydite workflow sets is unverified.
anchors:
  - path: .lydite/components.yml
    blob: ddf50b7b9f27
  - path: .github/workflows/ci-orchestration.yml
    blob: 714aa96d106f
confidence: suspect
---

In a scratch repo with `go.work`, `lydite test` and `lydite scan` passed for a dependent requiring an unreleased sibling with no replace, which `GOWORK=off go build` rejects, so a lydite component does not necessarily build as `GOWORK=off` CI does. A dependent with a directory replace builds identically either way (ADR-0006); a project requiring siblings at tags with no replace, such as `source/examples/greet`, sees siblings from the working tree. The CI lydite stage is a reusable workflow outside this repo (`ci-orchestration.yml`), passed no env, so its GOWORK setting is unverified, as is the local finding (not re-run).
