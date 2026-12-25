---
name: gt-token-cannot-touch-workflows
kind: gotcha
description: GITHUB_TOKEN cannot modify .github/workflows/**, so gt-sync never repairs workflow drift; Dependabot bumps of workflow files auto-merge only because that job uses the gt GitHub App's token.
anchors:
  - path: .github/workflows/gt-sync.yml
    blob: 71042377022c
  - path: .github/workflows/dependabot-auto-merge.yml
    blob: 5c1a3f26b8b8
  - path: .gt-repo.yaml
    blob: a659001d56f6
confidence: verified
---

`gt-sync.yml:7-11`: the weekly sync PR excludes workflow files, since GITHUB_TOKEN cannot create or update anything under `.github/workflows/**`; drift is only reported and needs a local `gt repo fleet sync`. No `permissions:` key can grant that scope (`dependabot-auto-merge.yml:22-24`), so do not try to widen them.

`dependabot-auto-merge.yml` can merge bumps that touch workflow files, because it mints a token from the GitHub App that `gt_bot_app` configures (`.gt-repo.yaml:76-78`, `dependabot-auto-merge.yml:162-177`). A repository without the App leaves them to a person or `gt repo fleet merge-pending` (`:24-25`). Bumps above minor always wait for review (`:15`). See [[dependabot-auto-merge-secrets-named-not-inherited]].
