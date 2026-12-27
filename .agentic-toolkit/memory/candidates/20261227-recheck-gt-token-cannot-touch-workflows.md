---
about: "recheck of gt-token-cannot-touch-workflows"
saw:
  - .gt-repo.yaml
targets: gt-token-cannot-touch-workflows
verdict: unchecked
---

.github/workflows/gt-sync.yml header still says workflow files are excluded; the rest was not re-read.
