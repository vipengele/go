---
about: "why source/examples/greet is the only Dependabot entry that groups go.vipengele.org bumps"
saw:
  - .gt-repo.yaml
  - .github/dependabot.yml
  - .github/workflows/dependabot-auto-merge.yml
---

`.gt-repo.yaml` declares the `siblings` group on `/source/examples/greet` alone.
`.github/workflows/dependabot-auto-merge.yml` reads the bump level from "from X to Y" in the pull
request title. Dependabot titles a group that moves two or more dependencies "bump the <group> group
... with N updates", so such a pull request is skipped and waits for a person; a group that moves
one keeps "from X to Y" and stays eligible. A group on a library project would end auto-merge
whenever two siblings move together. The example loses nothing: `TestGuide` keeps its pull request
red until `docs/guide/consumer.md` is updated by hand.
