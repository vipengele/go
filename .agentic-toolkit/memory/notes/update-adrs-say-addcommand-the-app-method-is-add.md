---
name: update-adrs-say-addcommand-the-app-method-is-add
kind: gotcha
description: ADR-0003 and ADR-0005 write app.AddCommand(...) but cli/core.App only has Add(cmd), one command per call; update's commands are updatecmd.Commands(cfg) []*spec.Command, not cobra.
anchors:
  - path: source/cli/core/app.go
    blob: a6ae2a584f1d
  - path: source/update/.golangci.yml
    blob: d61038215911
  - path: docs/adr/0068-the-app-owns-version-and-takes-hooks-as-options.md
    blob: e30aa2efd547
confidence: verified
---

`*App` has only `Add(cmd *spec.Command)` (`source/cli/core/app.go:215`), so a tool joins update's commands with `for _, c := range updatecmd.Commands(cfg) { app.Add(c) }`. ADR-0003:42 and ADR-0005:68 still write `AddCommand`; ADR-0068:29-30 and :85 record the correct name. Per ADR-0005 the command is framework-neutral and ADR-0003's cobra-in-updatecmd allowance is superseded: `source/update/.golangci.yml` denies cobra everywhere in update. `Config.Apply` returns `*Installed` with the backup kept; post-update hooks and Discard/Rollback stay with the caller.
