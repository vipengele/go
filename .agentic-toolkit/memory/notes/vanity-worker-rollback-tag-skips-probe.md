---
name: vanity-worker-rollback-tag-skips-probe
kind: gotcha
description: "Only ROLLBACK_TAG (tools/vanity-worker/v0.1.2) is a safe vanity-worker rollback target: older tags serve no R2 list, so the post-deploy go-get probe fails for them."
anchors:
  - path: .github/workflows/deploy-vanity-worker.yml
    blob: 4dfaf75d4c28
confidence: suspect
---

`deploy-vanity-worker.yml:43` sets `ROLLBACK_TAG: tools/vanity-worker/v0.1.2`. The post-deploy probe step (`:180`) runs only when the tag differs from `ROLLBACK_TAG`; the comment at `:172-174` says that tag's compiled-in module list holds `daemon` and none of the others, while later tags read the list from R2 and answer all four. A `workflow_dispatch` redeploy of v0.1.0 or v0.1.1 therefore deploys a Worker that cannot serve cli/spec, cli/core or commons, and the probe fails the job (message at `:211`). Moving `ROLLBACK_TAG`, or adding a project the probe must cover, means editing the workflow.

A Worker tag deploys Worker code only: the module list is read from R2 at request time, so a project added, moved or removed is served once `publish-vanity-modules` has published, not by a new tag (header `:3-6`).

Suspect: the claim about what each old tag's source contains came from the workflow comment and was not re-derived from the tag trees. See also [[vanity-worker-module-list-fails-closed]].
