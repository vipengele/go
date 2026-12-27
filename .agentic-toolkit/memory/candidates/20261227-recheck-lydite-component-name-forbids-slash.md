---
about: "recheck of lydite-component-name-forbids-slash"
saw:
  - .gt-repo.yaml
targets: lydite-component-name-forbids-slash
verdict: still-true
---

.lydite/components.yml still names nested projects with '-' (httpserver-openapi, ai-core) with the path in dir. The lydite load rejection itself was not reproduced.
