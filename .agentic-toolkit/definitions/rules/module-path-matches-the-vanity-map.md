---
description: A project's module path is go.vipengele.org/<path>, its directory relative to source/, suffixed /vN at a major version N of 2 or above, and its tag is source/<path>/vX.Y.Z; its entry in go-vanity's registry is deployed before its first release.
---

# A module path matches the vanity map

The `module` line of `source/<path>/go.mod` is `go.vipengele.org/<path>`, or
`go.vipengele.org/<path>/vN` from major version 2. The tag is the repository directory, `source/`
included: `source/<path>/vX.Y.Z`. Why: `go.vipengele.org` answers from go-vanity's registry with a
`go-import` naming `source/<path>` in `github.com/vipengele/go`, and the go command reads the module
from there and its versions from those tags. Any other `module` line makes every `go get` fail, and
only after the tag exists (and a tag cannot be moved).

- `go mod init go.vipengele.org/<path>` in a new project: pass the full vanity path.
- A new project needs a go-vanity registry entry before its first release: merge its `go.mod` here
  first, then add the entry under `go.vipengele.org` (key `<path>`,
  `repo: https://github.com/vipengele/go`, `dir: source/<path>`) in go-vanity; merging deploys it.
  Without a deployed entry the release stops after the tag with a draft Release; dispatching
  `toleo.yml` from `main` finishes it once the entry is live.
- Major version 2 or above: the `/vN` suffix is set in the release pull request of `vN.0.0`
  (toleo's `major-path-mismatch` guardrail enforces it, and `toleo release` rewrites dependents'
  `require`s and imports); the tag stays `source/<path>/vN.0.0` and the registry entry stays as is.
  Stop and confirm with the user before cutting a new major.
- Renaming or moving a project directory changes the module line, every import, the tag prefix and
  the registry entry together, and starts a new version history; tags under the old directory stay.
- A nested project (ADR-0060) follows the same formula at its own directory: `source/daemon/telemetry`
  is `go.vipengele.org/daemon/telemetry`, tagged `source/daemon/telemetry/vX.Y.Z`, with its own
  registry entry; a major version of the enclosing project leaves the nested path unchanged.

Example: `source/cli/core` is `module go.vipengele.org/cli/core`, released as `source/cli/core/v1.2.3`;
`source/commons` from `v2.0.0` is `module go.vipengele.org/commons/v2`, tagged `source/commons/v2.0.0`.
