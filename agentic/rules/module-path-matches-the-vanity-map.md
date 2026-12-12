---
description: A project's module path is go.vipengele.org/<path>, its directory relative to source/, and its tag is source/<path>/vX.Y.Z; its entry in go-vanity's registry is deployed before its first release.
---

# A module path matches the vanity map

The `module` line of `source/<path>/go.mod` is `go.vipengele.org/<path>`, where `<path>` is the
project's directory relative to `source/` (ADR-0004). That is the path `go.vipengele.org` serves
from the vanity map, the registry `configuration/registry.yaml` of vipengele/go-vanity (ADR-0047):
its `go-import` answer names `source/<path>` as the module's
subdirectory in `github.com/vipengele/go`, and the Go command then reads the module from there and
its versions from the tags `source/<path>/vX.Y.Z`. The tag is the repository directory, `source/`
included, even though the module path is not; any other module line makes every `go get` of the
module fail, and only after the tag is created. `verify-sibling-deps` fails a module path that is not
`go.vipengele.org/<path>`.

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
- A major version `v2` or above: the module path gains a `/v2` suffix after the path
  (`go.vipengele.org/<path>/v2`) and the tag stays `source/<path>/v2.0.0`.

## Example

`source/cli/core/go.mod`, released by the tag `source/cli/core/v1.2.3`:

```
module go.vipengele.org/cli/core
```
