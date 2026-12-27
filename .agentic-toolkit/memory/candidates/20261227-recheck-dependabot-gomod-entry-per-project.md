---
about: "recheck of dependabot-gomod-entry-per-project"
saw:
  - .gt-repo.yaml
targets: dependabot-gomod-entry-per-project
verdict: still-true
---

.gt-repo.yaml still lists one gomod entry per module and PRs #604, #826, #824 each added one plus a rendered dependabot.yml entry. Line numbers in the body were not re-checked.
