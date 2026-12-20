---
description: Go code that builds, tests or ships lives in a project under source/; nothing else at the repo root builds.
---

# All code lives under `source/`

Every package, command, script, `go.mod`, `go.sum` and tool config that builds, tests or ships as
part of the framework belongs to a project under `source/<path>/` (ADR-0001, ADR-0004). The repo
root holds only what crosses projects: `.github/`, `.lydite/`, `.serena/`, `.gt*.yaml`,
`.toleo*`, `go.work`, `docs/`, `CONTEXT.md`, `README.md`, `LICENSE`.

Why: CI selects projects by their `source/` directory, so a root `go.mod` would never be built or
tested, and no tag the release workflow accepts could version it.

- New package or command: put it in an existing project, or start a project with its own `go.mod`.
- Tooling that is not a Go project (a deployment, a service, a generator in another language) lives
  in a repository of its own, as the service behind `go.vipengele.org` lives in vipengele/go-vanity
  (ADR-0047), not under `source/` and not in a new root directory.
- No root `Makefile` that runs every project and no root `.golangci.yml`: shared config is repeated
  per project (`source/<path>/.golangci.yml`) or left at golangci-lint's defaults.
