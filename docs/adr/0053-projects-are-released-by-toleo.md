# Projects are released by toleo

Status: accepted. It supersedes
`0006-a-sibling-is-developed-by-a-directory-replace-and-released-dependency-first.md`,
`0037-a-release-is-the-merge-of-its-notes.md` and
`0038-a-dependent-is-released-from-a-release-commit.md`. It changes who creates the tag of
`0001-each-project-is-a-go-module-released-by-its-own-prefixed-tag.md`, where
`0004-projects-nest-and-take-vanity-module-paths.md` reads a project's major version from, and how
`0002-a-cross-project-dependency-is-a-released-version-linked-locally-by-go-work.md` is read today.
It moves the release's check of the vanity host of `0047-go-vipengele-org-is-served-by-go-vanity.md`
from before the tag to the announce. It leaves the tag form of ADR-0001 and ADR-0004, that host and
the tool release workflow of
`0033-a-tool-releases-through-the-update-release-workflow-pinned-at-the-update-tag.md` as they are.

Every library project is released by [toleo](https://github.com/pedromvgomes/toleo). `.toleo.yaml`
lists every library project as a Go module, and the `toleo*.yml` workflows validate, build,
tag and announce them. A release is opened by `toleo release`, which writes each planned project's
`CHANGELOG.md`, moves every sibling `require` to its planned version and records the plan in
`.toleo/release.yaml` in a pull request of its own. Merging that pull request starts `toleo.yml`,
which releases the planned projects one at a time, a project never before the siblings it requires.
The tag of a project stays `source/<path>/vX.Y.Z`: toleo's default tag prefix is the module's
directory, which is the prefix the go command reads (ADR-0004).

## The rules

- **toleo is the only release path.** No other workflow, script or skill tags a project. There are
  no release notes files, no release commit and no strict mode: a project's history is its
  `CHANGELOG.md`, which toleo writes and the GitHub Release quotes.
- **No `replace` between siblings.** A project requires a sibling at one of the sibling's tags. A
  sibling with no tag yet is required at `v0.0.0`, and that tag is pushed by hand on `main` before
  the first project requires it: the go command fetches a required version even in workspace mode,
  and a version with no tag cannot be fetched. toleo's `release-guardrails` refuse a `replace` in a
  releasing project, and the release pull request moves every sibling `require` to the planned
  version, so nobody edits a sibling version by hand for a release.
- **A sibling is developed through `go.work`.** The committed root `go.work` lists every project, so
  a project builds against its siblings as they sit in the checkout, locally and in CI. `go.work`
  stays committed: the `/go.work` ignore line `toleo init` suggests is not added.
- **Every sibling release releases its dependents.** `defaults.bump_on: all` makes a release of any
  sibling a patch release of every project that requires it, directly or through others.
- **Between releases, nothing checks a `go.mod`'s shape.** `ci-build.yml` and `ci-test.yml` build,
  vet and test each affected project in workspace mode and run no `go mod tidy`. The shape is checked
  where it is published: `toleo release` and `toleo publish` refuse a `replace`, a local path, a
  pseudo-version, an unreleased or stale sibling and a major version that disagrees with the module
  path (`major-path-mismatch`) before any tag exists. `toleo-validate.yml` runs `go mod tidy -diff`
  and `go build` with `GOWORK=off` for each planned project of a release pull request, and
  `toleo-build.yml` runs tidiness, `gofmt`, `golangci-lint`, `go vet`, `go build` and the suite for
  each project before its tag, with `GOWORK=off` against a local proxy that serves the planned
  versions of its siblings (`toleo init --release`).
- **Examples are not released.** `.toleo.yaml` excludes `source/examples`. An example is never
  tagged, requires the projects it demonstrates at their tags, and builds and tests in CI with
  `GOWORK=off`, as a consumer of those tags would.
- **A release is its own pull request.** `toleo release` opens it from an up-to-date `main` and it
  carries nothing but the release. A build that fails after the merge leaves that project untagged;
  the fix lands on `main` and a new release pull request replaces the plan. An announce that stops
  because `go.vipengele.org` does not serve the project leaves its tag and a draft Release; once
  go-vanity has deployed the entry, dispatching `toleo.yml` from `main` finishes it.
- **go-vanity serves only what its registry lists.** `toleo publish --verify` in the announce job
  resolves the version through `go.vipengele.org`, which answers only for a project with an entry in
  vipengele/go-vanity's `configuration/registry.yaml` (ADR-0047). A project without a
  registry entry cannot finish its announce, so `httpclient`, `httpserver` and `postgres` need one
  before their first release.
- **`release-tool.yml` is untouched.** It is the reusable workflow of tools built on `update`, not
  this repository's release. A tool pins it by the commit of `source/update/vX.Y.Z`, and toleo tags
  `update` in that form, so every pin stays valid and every later `update` release can be pinned the
  same way.

## Considered options

- **Keep the notes-and-tag release beside toleo, and move projects over one at a time.** Two
  release paths would each decide what is pending from their own records, notes files for one and
  `.toleo/release.yaml` and the tags for the other, and disagree about the same project. The notes
  files would also duplicate the changelog toleo writes. One pull request switches every project.
- **Keep the directory `replace` and drop it on a release commit (ADR-0038).** The
  `release-guardrails` refuse a `replace` in a releasing project, and a release commit that is on no
  branch is a second `go.mod` nobody reviewed. toleo moves the `require` in the reviewed release pull
  request instead.
- **Ignore `go.work`, as `toleo init` suggests.** Without a committed workspace CI could build a
  project only from its own `go.mod`, and a dependent that uses an unreleased change of a sibling
  could not build on `main` at all.
- **`bump_on` unset, or a list per project.** Unset, a project releases only on its own commits, and
  its `require` keeps pinning the sibling version it was released against, so a sibling's fix
  reaches the dependent's consumers only when they require the sibling themselves or the dependent
  happens to release. A list per project is a second dependency graph to keep in step with the
  `require`s. `all` follows the `require`s; its cost is that a `commons` release patches every
  project that requires it.
- **Keep `verify-sibling-deps` between releases.** It would fail on `main` whenever a project
  requires a sibling that has no tag, and its strict mode reads notes files that no longer exist.
  toleo's guardrails make the same refusals at the point a `go.mod` is published.
- **`go mod tidy` in ordinary CI.** Tidy reads only the project's `go.mod`, never the workspace, so
  it fails on `main` for a dependent that uses a sibling change released by no tag yet. The release
  pull request and the build before each tag prove tidiness against the versions being released.
- **Release the examples with toleo.** An example is not for `go get`; tagging it would publish a
  version nobody consumes, and `bump_on: all` would release it on every release of what it uses.
- **Release in the same pull request that adds toleo.** `toleo.yml` starts on a change to
  `.toleo/release.yaml` on `main`, so the pipeline has to be on `main` before a release plan merges,
  and `toleo release` resets its branch from an up-to-date `main`.

## Consequences

- **A release reviewer reads one diff.** The changelogs, the moved `require`s and `go.sum` lines,
  and the plan are all in the release pull request, and that is what is tagged.
- **`main` can hold a project that does not build alone.** A dependent that uses an unreleased
  sibling change builds in the workspace and fails with `GOWORK=off` until both are released
  together. The release's validate and build stages build it with `GOWORK=off` against the planned
  versions, so it is never tagged that way.
- **A new sibling needs a hand-pushed `v0.0.0` tag on `main`** before another project requires it,
  and a go-vanity registry entry before its first release is announced.
- **A `commons` release patches every project that requires it**, and so does a release of any
  sibling low in the graph.
- **A partial release is finished, never repeated.** Tags are permanent; a failed build is fixed
  forward with a new release pull request, and a stopped announce with a dispatch of `toleo.yml`.
