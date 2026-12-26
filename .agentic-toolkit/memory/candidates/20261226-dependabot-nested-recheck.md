---
about: "each nested project still has its own dependabot gomod entry in .gt-repo.yaml"
saw:
  - .gt-repo.yaml
  - .github/dependabot.yml
targets: dependabot-gomod-entry-per-project
verdict: still-true
---

`.gt-repo.yaml:19` starts `dependabot:`; `:57` is daemon/telemetry, `:63` httpserver/openapi,
`:77` examples/greet (the note's `:73` is now `:77`). `.github/dependabot.yml:1` says it is managed by gt.
