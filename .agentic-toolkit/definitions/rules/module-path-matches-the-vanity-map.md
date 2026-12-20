---
description: A project's module path is go.vipengele.org/<path>, its directory relative to source/, suffixed /vN at a major version N of 2 or above, and its tag is source/<path>/vX.Y.Z; its entry in go-vanity's registry is deployed before its first release.
---

# A module path matches the vanity map

The `module` line of `source/<path>/go.mod` is `go.vipengele.org/<path>`, where `<path>` is the
project's directory relative to `source/` (ADR-0004), or `go.vipengele.org/<path>/vN` once the
project is at a major version N of 2 or above. That is the path `go.vipengele.org` serves
from the vanity map, the registry `configuration/registry.yaml` of vipengele/go-vanity (ADR-0047):
its `go-import` answer names `source/<path>` as the module's
subdirectory in `github.com/vipengele/go`, and the Go command then reads the module from there and
its versions from the tags `source/<path>/vX.Y.Z`. The tag is the repository directory, `source/`
included, even though the module path is not; any other module line makes every `go get` of the
module fail, and only after the tag is created.

The major version is the version toleo releases. Its `major-path-mismatch` guardrail, in
`toleo release` and `toleo publish`, refuses a release at `vN.x.y` with N of 2 or above unless the
`module` line carries `/vN`, and a release at `v0` or `v1` whose `module` line carries a suffix
(ADR-0053). A release that starts a major version therefore changes the `module` line in its
release pull request: `toleo release` moves the module to the path of the new major, and rewrites
every dependent's `require` and imports, once confirmed or with `--migrate`. The registry entry
stays as it is: go-vanity answers `go.vipengele.org/<path>/vN` through the entry for `<path>`, its
`go-import` prefix, and accepts either `module` line.

The registry is edited by hand, so a new project needs its entry there before its first release:
its `go.mod` merges to `main` here, then a pull request to go-vanity adds the entry under
`go.vipengele.org` (key `<path>`, `repo: https://github.com/vipengele/go`, `dir: source/<path>`),
and merging it deploys the change. go-vanity's check reads the `go.mod` from this repository's
`main`, so the entry cannot merge first. The announce job of `toleo.yml` runs
`toleo publish --finalize --verify`, which retries resolving the new version through
`go.vipengele.org` for up to 5 minutes; a project with no deployed entry does not answer, so its
release stops with the tag and a draft Release, and dispatching `toleo.yml` from `main` finishes it
once the entry is deployed.

## Applies to

- `go mod init` in a new project: pass the full vanity path, `go mod init go.vipengele.org/<path>`.
- A rename or move of a project directory: the module line, every import of the module, the tag
  prefix and its entry in go-vanity's registry all change together. A tag already created cannot be moved, so a
  renamed or moved project starts a new version history, and tags under the old directory stay
  where they are.
- A major version `v2` or above: the module path gains a `/vN` suffix after the path
  (`go.vipengele.org/<path>/v2`), set in the release pull request of `v2.0.0`, and the tag stays
  `source/<path>/v2.0.0`. A dependent requires the suffixed path at its tag, and `go.work` resolves
  it to `source/<path>`, the project that owns it.
- A nested project (ADR-0060): the same formula at its own directory. `source/daemon/telemetry` is
  `go.vipengele.org/daemon/telemetry`, tagged `source/daemon/telemetry/vX.Y.Z`, with its own registry
  entry keyed `daemon/telemetry`; the enclosing `daemon` keeps its module path, tags and entry, and
  a major version of `daemon` (`go.vipengele.org/daemon/v2`) leaves the nested path unchanged.

## Example

`source/cli/core/go.mod`, released by the tag `source/cli/core/v1.2.3`:

```
module go.vipengele.org/cli/core
```

`source/commons/go.mod` from the release pull request of `v2.0.0` on, released by the tag
`source/commons/v2.0.0`:

```
module go.vipengele.org/commons/v2
```

`source/daemon/telemetry/go.mod`, a project nested inside `daemon`, released by the tag
`source/daemon/telemetry/v0.1.0`:

```
module go.vipengele.org/daemon/telemetry
```
