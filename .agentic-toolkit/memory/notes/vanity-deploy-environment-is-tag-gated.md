---
name: vanity-deploy-environment-is-tag-gated
kind: rationale
description: The vanity Worker deploys only from a main-reachable tools/vanity-worker/v* tag, and the credential-holding environment's own tag policy (live setting, not in git) is what keeps a branch deploy from reaching the token.
anchors:
  - path: .github/workflows/deploy-vanity-worker.yml
    blob: 4dfaf75d4c28
confidence: suspect
---

In `.github/workflows/deploy-vanity-worker.yml`: the header (`:8-13`) says a deploy runs only from a tag that points at a commit on main, and a redeploy or rollback is a `workflow_dispatch` naming an existing tag. The `tag` job holds no credential (`permissions: contents: read`, `:49-50`), checks the regex (`:69`), checks out `refs/tags/<tag>` (`:80`) and requires `git merge-base --is-ancestor HEAD origin/main` (`:89`). Only `deploy` is in environment `cloudflare-production` (`:98`), and `announce` is the only writer (header `:15-20`). Workflow-level `permissions: {}` (`:40`) makes each job opt in. No ADR records this; ADR-0004 only says what the Worker is.

Suspect, from the explorer's `gh api` read on 2026-10-17 and not in git, so re-check before relying on it: the environment has one deployment policy of type `tag`, `tools/vanity-worker/v*`, and `CLOUDFLARE_API_TOKEN` is an environment secret. If so, adding a push-to-main deploy needs a second (branch) policy, which widens who can reach the token. The same read found no tag ruleset or tag protection, so anyone with write access can push a `tools/*` tag; the only ruleset targets `refs/heads/main`.

See also [[vanity-worker-rollback-tag-skips-probe]].
