---
about: "nested lydite components are still named with '-' and keep the real path in dir"
saw:
  - .lydite/components.yml
targets: lydite-component-name-forbids-slash
verdict: still-true
---

`.lydite/components.yml:139-140` is `name: httpserver-openapi`, `dir: source/httpserver/openapi`.
Only the naming convention was re-read; lydite's load-time rejection was not re-run.
