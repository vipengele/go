# Vipengele Go

The Go libraries of the vipengele platform. Each **project** is a self-contained Go module in a
directory at any depth under `source/` (ADR-0004), with the vanity module path
`go.vipengele.org/<path>` (`<path>` is its directory relative to `source/`). A project is released
alone, by the tag `source/<path>/vX.Y.Z` (ADR-0001), which toleo creates when the release pull
request merges (ADR-0053). `CONTEXT.md` holds the glossary (Project, Grouping directory, Nested
project, Package, Release, Prefixed tag, Workspace, Sibling): use its terms when naming things.
`docs/adr/` holds the decisions: read the relevant ADR before revisiting one. A number names one
record (CI preflight refuses a second): give a new record the next free number.
`docs/THREAT_MODEL.md` holds the trust, logging and risk rules, and `docs/ARCHITECTURE.md` the map of the
projects and their invariants.

The path rules (module path, `go` directive, siblings, nothing at the repo root, contexts) are in
`.claude/rules/`; they are not repeated here.

## Things the tree does not tell you

- A directory under `source/` is a project (has a `go.mod`) or a grouping directory (`source/cli`,
  no `go.mod`). A project may contain a nested project, a module with its own `go.mod` that the
  enclosing module leaves out (`source/daemon/telemetry`); every `go.mod` under `source/` is a
  project (ADR-0060). The adapter wiring a project to telemetry is that project's own nested
  project; `source/telemetry` knows no project.
- `source/examples` holds projects that demonstrate released projects. An example is never tagged
  (`.toleo.yaml` excludes it), requires its siblings at their tags with no `replace`, and builds
  with `GOWORK=off`. `docs/guide/consumer.md` is checked by `source/examples/greet`
  (`TestGuide`, `TestRelease`) and by `guide-snippets.yml`, which is path-filtered, not a `ci-*` file.
- `go.vipengele.org` is served by a different repository, vipengele/go-vanity, from its
  hand-edited `configuration/registry.yaml` (ADR-0047). Nothing here serves or publishes the vanity
  map. A new project resolves only after its `go.mod` is on `main` and then its registry entry is
  merged and deployed, in that order (go-vanity's check reads `go.mod` from `main`).
- Consumers need the patched Go 1.27 release the `go` directives name. The vanity path itself works
  from 1.25, the first release that reads the four-field `go-import` tag's subdirectory.
- `go.work` is committed and lists every project; local work and CI build every project but the
  examples through it (ADR-0053).
- `.toleo.yaml` sets `defaults.bump_on: all` (a sibling's release patches every project requiring
  it), and its `exclude` list names `source/examples`, which no release tags.
  `.toleo/release.yaml` and each `CHANGELOG.md` are written by toleo.
- `.github/workflows/toleo.yml` is rendered from `.toleo.yaml` by `toleo repo sync` and `ci-orchestration.yml`
  from `.gt-repo.yaml` by `gt repo sync` (the file's stages: preflight, build, test); edit
  the source and re-sync, never the output. `toleo-validate.yml`, `toleo-build.yml` and
  `toleo-ship.yml` are hand-written.
- The job edges of `toleo.yml` follow the sibling `require`s of the released projects: after adding
  or removing one in a `go.mod`, run `toleo repo sync`, or `toleo repo check` fails the next release.
- CI builds only the projects a change affects, dependents included
  (`.github/actions/changed-projects`, logic in `detect.sh`, tested by `detect_test.sh`). A change to a
  shared CI file (`ci-*.yml`, `toleo*.yml`, the actions, `.lydite/`, `.toleo.yaml`, `go.work`,
  `go.work.sum`) selects every project; a change to docs or agent instructions selects none.
  A change inside a nested project selects it and its dependents, not the enclosing project.
- `ci-build.yml` runs no `go mod tidy` and checks no `go.mod` shape, on purpose: a dependent may use
  a sibling change no tag carries yet. The release proves tidiness and the guardrails (ADR-0053).
- `ci-test.yml` has container-backed jobs (`test-supervisor` for `daemon`, `test-postgres` for
  `postgres` and `postgres/telemetry`, `test-s3` for `filestore/s3`). They fail on a skipped test,
  since a skipped test exits 0. It also has `test-keychain`, which runs `keychain`'s suite on macOS
  against the real `/usr/bin/security` and likewise fails on a skipped test.
  `source/postgres/testdata/compose.yaml` and
  `source/filestore/s3/testdata/compose.yaml` are the local recipes for the same containers.
  Coverage is gated separately by `lydite`.
- `.github/workflows/release-tool.yml` is the reusable workflow tools built on
  `go.vipengele.org/update` release through. A tool pins it by the commit SHA of the tag
  `source/update/vX.Y.Z`, written `@<sha> # source/update/vX.Y.Z`, so a change to it reaches tools
  only through an `update` release.

## Commands (run from `source/<path>`)

```bash
go build ./... && go vet ./...
go test -race -shuffle=on ./...
gofmt -l .            # CI fails on any output
golangci-lint run     # v2, the version pinned in ci-build.yml
go mod tidy           # the release fails when this changes go.mod or go.sum
```

From the repository root, `toleo status -v` shows what each project would release and why, and
`toleo verify` checks every `go.mod` against the release guardrails and the existing tags.

## Adding a project

Add a component in `.lydite/components.yml`, a `gomod` entry in `.gt-repo.yaml` followed by
`gt repo sync`, and a `use` line in `go.work`, each at the full nested directory
(`./source/cli/core`), and a row in the project table of `README.md`. A library project also needs a
module in `.toleo.yaml` followed by `toleo repo sync`, and a `v0.0.0` tag on `main` before another
project requires it. The registry entry in go-vanity follows the `go.mod` merge (see above); a
release's announce waits up to 5 minutes for it, then stops.

## Releasing

Releases are made by toleo when a release pull request merges; the `cut-a-release` skill walks the
sequence. A tag is permanent: open the release pull request freely, merge it only on the user's say-so, and
do not merge a second one before the first one's pipeline has finished. A failed build leaves the
project untagged: fix forward on `main` and open a new release pull request. A consumer runs
`go get go.vipengele.org/<path>@vX.Y.Z` (`.../<path>/vN@vN.Y.Z` from major version 2).
