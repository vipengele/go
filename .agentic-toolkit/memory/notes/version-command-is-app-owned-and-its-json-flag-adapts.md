---
name: version-command-is-app-owned-and-its-json-flag-adapts
kind: gotcha
description: cli/core's App adds the version command to every root, so a tool adding its own version gets an invalid command tree, and version declares a local --json only when the App lacks the standard one.
anchors:
  - path: source/cli/core/app.go
    blob: a6ae2a584f1d
  - path: source/cli/core/command/version/version.go
    blob: 3dd8f5d90b24
confidence: verified
---

`app.go:27-29` documents that the App owns `version` and a tool must not add one; the root is validated on every call (`:237`), so a duplicate exits 1 as an invalid tree. `app.go:247-249`: without `WithJSON`, `--json` is a local flag of `version`; with it, `version` declares none and reads the standard flag, because `Command.Validate` rejects a descendant flag colliding with an inherited one. Dropping the local flag would make `version --json` exit 2 for tools without `WithJSON` and break `update`'s `<staged> version --json` preflight. `version.New` is at `command/version/version.go:31`.
