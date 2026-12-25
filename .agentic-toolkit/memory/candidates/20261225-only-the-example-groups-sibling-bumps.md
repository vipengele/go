---
about: "why source/examples/greet is the only Dependabot entry that groups go.vipengele.org bumps"
saw:
  - .gt-repo.yaml
  - .github/dependabot.yml
  - .github/workflows/dependabot-auto-merge.yml
---

`.gt-repo.yaml` declares the `siblings` group on `/source/examples/greet` alone.
`.github/workflows/dependabot-auto-merge.yml` reads the bump level from "from X to Y" in the pull
request title, which a grouped title does not carry, so a grouped pull request is skipped and waits
for a person. The example waits for one anyway, since its bump needs `docs/guide/consumer.md`
updated by hand; a group on a library project would end its auto-merge.
