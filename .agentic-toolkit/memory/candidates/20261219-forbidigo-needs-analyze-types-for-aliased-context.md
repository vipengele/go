---
about: "forbidigo only catches an aliased context import (c.TODO()) when analyze-types is true, so every project's .golangci.yml sets it next to the context.Background/TODO pattern"
saw:
  - source/commons/.golangci.yml
  - source/cli/spec/completioninstall/install.go
---

Each project's `.golangci.yml` forbids `^context\.(Background|TODO)$` with
`linters.settings.forbidigo.analyze-types: true`; without it an aliased import
(`c "context"; c.TODO()`) passes with no finding (`source/commons/.golangci.yml`). Test-kit
paths are excluded per project (`logging/(logging\.go|logtest/)` in commons, `daemontest` and
`servicetest` in daemon, `wakertest` in jobs/core). Where a public seam takes no context, the
call site carries `//nolint:forbidigo // <reason>` (`source/cli/spec/completioninstall/install.go`, `run`).
