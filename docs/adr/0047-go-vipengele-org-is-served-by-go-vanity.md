# `go.vipengele.org` is served by vipengele/go-vanity

Status: accepted. It supersedes
`0016-the-vanity-module-list-is-published-as-data-to-r2-from-main.md` entirely, and these parts of
`0004-projects-nest-and-take-vanity-module-paths.md`: the paragraphs of "How `go.vipengele.org/...`
resolves" that place the host in a Worker under `tools/` and the paragraph on `tools/`, the `tools/`
exception it adds to the rule `all-code-lives-under-source`, the premise of its rejected option "The
Worker under `source/`", and its consequence "A new project needs a Worker deploy before its first
tag". It changes what the validation rule of `0037-a-release-is-the-merge-of-its-notes.md` waits
for.

`go.vipengele.org` is served by the repository
[vipengele/go-vanity](https://github.com/vipengele/go-vanity), from its hand-edited registry,
`configuration/registry.yaml` (go-vanity's ADR-0001). One Worker there serves every vanity host,
and merging a pull request to the registry deploys it. This repository no longer holds the Worker,
its module list or the workflows that published and deployed them.

The `go-import` answer is unchanged. `https://go.vipengele.org/<path>?go-get=1` still answers

```html
<meta name="go-import" content="go.vipengele.org/<path> git https://github.com/vipengele/go source/<path>">
```

so the module paths, the tag form `source/<path>/vX.Y.Z` and everything a consumer writes stay as
ADR-0004 decides them.

## The rules

- **A project resolves once it has a registry entry.** The entry is keyed by the project's path
  relative to `source/` under the host `go.vipengele.org`, with this repository as `repo` and
  `source/<path>` as `dir`:

  ```yaml
  go.vipengele.org:
    account: personal
    modules:
      cli/core:
        repo: https://github.com/vipengele/go
        dir: source/cli/core
  ```

  go-vanity's CI checks that the `go.mod` at `dir`, on this repository's default branch, declares
  `module go.vipengele.org/<path>`, or `go.vipengele.org/<path>/vN` on a major version of 2 or
  more, which the same entry serves.
- **A new project is added in this order.** Its `go.mod` merges to `main` here; a pull request adds
  its entry to go-vanity's `configuration/registry.yaml`, whose check needs that `go.mod` already on
  `main`; merging that pull request deploys the Worker; then the project can be released.
- **The release still checks the host.** Validation retries
  `https://go.vipengele.org/<path>?go-get=1` for up to `RELEASE_WORKER_TIMEOUT` seconds before it
  tags, as ADR-0037 has it. A project with no registry entry never answers, so its release waits out
  the timeout and fails with a message that names the registry. A pull request that adds a project
  together with its notes therefore fails its release; once the entry is merged and deployed, a
  re-run or the next sweep releases it.
- **No `tools/` directory.** With the Worker gone, nothing here is tooling outside a project, and
  the rule `all-code-lives-under-source` has no exception. Tooling that is not a Go project lives in
  a repository of its own, as the vanity service now does.
- **No check here that a project is registered.** This repository does not compare
  `source/**/go.mod` with the registry.

## Considered options

- **Keep the Worker here and make it serve other repositories.** Every repository whose modules it
  serves would change through pull requests to this one, and this repository's CI would carry
  TypeScript, a Cloudflare deploy and its credentials for hosts that are not its concern. A
  repository that owns the registry and the Worker is the one place a host or a module is added.
- **Generate the registry entries from `source/**/go.mod`, as ADR-0016 did.** go-vanity serves
  hosts and repositories it cannot scan, so its registry is edited by hand; an entry generated from
  one repository would be the exception it has no reason to keep.
- **A check in this repository's CI that every project has a registry entry.** It would fail the
  very pull request that adds the project: the entry cannot merge before the `go.mod` is on `main`,
  because go-vanity's check reads it there. The release's own check of the host catches a missing
  entry at the point it matters.

## Consequences

- **A new project waits on a second repository.** Between its `go.mod` merging and its registry
  entry deploying, its path does not resolve, and a release of it fails.
- **An outage of go-vanity's Worker breaks resolution**, as ADR-0004 records for the Worker it
  replaces: a `go get` not served from a cache fails, and a release's validation and `announce` fail
  until the host answers again; a re-run then finishes the release.
- **A renamed or moved project** changes its registry entry in go-vanity as well as its module line,
  imports and tag prefix here.
- **Cleanup outside the repository.** The GitHub Environments `vanity-modules` and
  `cloudflare-production`, the R2 bucket that held `modules.json` and the `tools/vanity-worker/v*`
  tags are not files of this repository; removing them is done by hand, outside this change.
