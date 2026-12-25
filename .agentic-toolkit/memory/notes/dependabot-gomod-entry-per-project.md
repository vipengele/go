---
name: dependabot-gomod-entry-per-project
kind: gotcha
description: dependabot.yml has one gomod entry per module and is generated from .gt-repo.yaml, so a new source/<project> gets no Go updates until the entry is added there and gt repo sync is run.
anchors:
  - path: .github/dependabot.yml
    blob: de0c593c846a
  - path: .gt-repo.yaml
    blob: a659001d56f6
confidence: verified
---

Dependabot does not discover modules, so every project needs its own gomod entry, nested projects (`/source/daemon/telemetry`, `.gt-repo.yaml:57`) and `/source/examples/greet` (`:73`) included. A grouping directory with no `go.mod`, such as `source/cli`, has none. A missing entry fails silently.

`.github/dependabot.yml:1` is "Managed by gt": the entry goes in the `dependabot:` list of `.gt-repo.yaml` (`:19-73`), then `gt repo sync` renders it; a hand edit of the YAML would be lost. `.gt-repo.yaml` pins only deliberate overrides: cooldown, commit prefixes and schedules live in gt's templates, and sync removes a value that restates a gt default (`.gt-repo.yaml:4-6`, `:13-16`).
