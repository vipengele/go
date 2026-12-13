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

The major version is read from the release notes. `verify-sibling-deps` requires `/vN` when the
highest version among `docs/release-notes/<path>/` is `vN.x.y` with N of 2 or above, and no suffix
when there are no notes or the highest is at `v0` or `v1`; the release validation requires the same
of the version it tags. A release that starts a major version therefore changes the `module` line
in the pull request that adds its notes, and both checks fail any other line. The registry entry
stays as it is: go-vanity answers `go.vipengele.org/<path>/vN` through the entry for `<path>`, its
`go-import` prefix, and accepts either `module` line.

The registry is edited by hand, so a new project needs its entry there before its first release:
its `go.mod` merges to `main` here, then a pull request to go-vanity adds the entry under
`go.vipengele.org` (key `<path>`, `repo: https://github.com/vipengele/go`, `dir: source/<path>`),
and merging it deploys the change. go-vanity's check reads the `go.mod` from this repository's
`main`, so the entry cannot merge first. The release validation retries
`https://go.vipengele.org/<path>?go-get=1` for up to 5 minutes before it tags; a project with no
deployed entry does not answer, so its release fails with a message naming the registry, and a
re-run or a later push to `main` retries it once the entry is deployed.

## Applies to

- `go mod init` in a new project: pass the full vanity path, `go mod init go.vipengele.org/<path>`.
- A rename or move of a project directory: the module line, every import of the module, the tag
  prefix and its entry in go-vanity's registry all change together. A tag already created cannot be moved, so a
  renamed or moved project starts a new version history, and tags under the old directory stay
  where they are.
- A major version `v2` or above: the module path gains a `/vN` suffix after the path
  (`go.vipengele.org/<path>/v2`), set in the pull request that adds
  `docs/release-notes/<path>/v2.0.0.md`, and the tag stays `source/<path>/v2.0.0`. A dependent
  requires the suffixed path and replaces it by `source/<path>`, the project that owns it.

## Example

`source/cli/core/go.mod`, released by the tag `source/cli/core/v1.2.3`:

```
module go.vipengele.org/cli/core
```

`source/commons/go.mod` once `docs/release-notes/commons/v2.0.0.md` exists, released by the tag
`source/commons/v2.0.0`:

```
module go.vipengele.org/commons/v2
```
