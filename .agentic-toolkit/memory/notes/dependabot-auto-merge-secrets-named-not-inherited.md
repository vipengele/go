---
name: dependabot-auto-merge-secrets-named-not-inherited
kind: gotcha
description: "The Dependabot auto-merge job must stay inline in its workflow: it reads the App credentials from the gt-bot environment, which a job called through uses: cannot read."
anchors:
  - path: .github/workflows/dependabot-auto-merge.yml
    blob: 5c1a3f26b8b8
  - path: .gt-repo.yaml
    blob: a659001d56f6
confidence: verified
---

`dependabot-auto-merge.yml:17-20` gives the reason the whole job lives in the file: a job called through `uses:` cannot read the secrets of the environment it joins, and a caller job cannot join an environment. Moving it behind a reusable workflow would leave the credentials empty.

The job has `environment: gt-bot` (`:66`), which holds the variable APP_CLIENT_ID and the secret APP_PRIVATE_KEY and, by the workflow's comment (`:62-65`), admits deployments from the default branch alone, so a run on any other ref is refused before a step runs.

`gt_bot_app` (`.gt-repo.yaml:76-78`) opts in to the App. With it set, a missing credential fails the run (`dependabot-auto-merge.yml:149-160`) instead of falling back to GITHUB_TOKEN, which would skip every workflow-touching bump on a green run. See [[gt-token-cannot-touch-workflows]].
