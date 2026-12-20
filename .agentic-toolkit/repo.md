# Vipengele Go

The `vipengele/go` repo: the Go libraries of the vipengele platform, holding **projects** — each a
self-contained Go module in a directory at any depth under `source/` (ADR-0004), with the vanity
module path `go.vipengele.org/<path>`, where `<path>` is its directory relative to `source/`. A
project is released alone, by the tag `source/<path>/vX.Y.Z` (ADR-0001), which toleo creates when
the release pull request `toleo release` opens merges (ADR-0053). See `CONTEXT.md` for the
glossary (Project, Grouping directory, Nested project, Package, Release, Prefixed tag, Workspace,
Sibling) before
naming things.

**No code at the repo root** — the Go framework, everything that builds, tests or ships, lives
under `source/`; tooling that is not a Go project lives in a repository of its own
(`agentic/rules/all-code-lives-under-source.md`).

## Layout

- `source/<path>/` — one Go module per project, with its own `go.mod`, `go.sum` and, where it
  differs from the repo default, `.golangci.yml`. A project may sit at any depth: a directory under
  `source/` is either a project, holding a `go.mod`, or a grouping directory (`source/cli`), holding
  projects and no `go.mod` (ADR-0004). A project may contain a nested project, a module with its own
  `go.mod` that the enclosing module leaves out (`source/daemon/telemetry`, the module
  `go.vipengele.org/daemon/telemetry`, tagged `source/daemon/telemetry/vX.Y.Z`); every `go.mod`
  under `source/` is a project (ADR-0060).
- `source/<project>/telemetry` — the adapter wiring a project to telemetry is the project's own
  nested project, requiring it and `telemetry/core`; `source/telemetry` holds only `telemetry/core`
  and knows no project (ADR-0060).
- `source/examples` — a grouping directory holding examples: projects that demonstrate released
  projects. An example is never tagged (`.toleo.yaml` excludes `source/examples`); it requires its
  siblings at their tags, carries no `replace` and builds in CI with `GOWORK=off`.
  `docs/guide/consumer.md` is checked by the tests of `source/examples/greet` (`TestGuide`,
  `TestRelease`) and by `.github/workflows/guide-snippets.yml`, which is path-filtered and not a
  `ci-*` file.
- The module path is `go.vipengele.org/<path>`, not the repository path: `source/cli/core` is
  `go.vipengele.org/cli/core`, and its packages are `go.vipengele.org/cli/core/<package>`. The tag
  is the repository directory, `source/` included: `source/cli/core/vX.Y.Z`
  (`agentic/rules/module-path-matches-the-vanity-map.md`). The `go` directive names a full patch
  release (`agentic/rules/go-directive-names-a-patched-release.md`). Public packages are
  subdirectories; everything not meant for consumers lives under `internal/`.
- Consumers need Go 1.27 or later, the release every project's `go` directive names.
  `go.vipengele.org` answers with the four-field `go-import` tag, whose subdirectory field releases
  before 1.25 ignore, so 1.25 is the technical minimum for the vanity path.
- `go.vipengele.org` is served by the separate repository vipengele/go-vanity, from its hand-edited
  registry `configuration/registry.yaml`; merging a registry pull request deploys it (ADR-0047).
  Nothing in this repository serves or publishes the vanity map. A new project resolves once its
  `go.mod` is on `main` and its registry entry is merged and deployed, in that order: go-vanity's
  check reads the `go.mod` from `main`.
- `go.work` — committed, lists every project. Local development and CI build every project but
  the examples through it (ADR-0053).
- A dependency on a sibling project is a `require` of `go.vipengele.org/<path>` at one of the
  sibling's tags, never a pseudo-version and never with a `replace`; `go.work` builds the dependent
  against the sibling's directory. A sibling with no tag is required at `v0.0.0`, a tag pushed by hand
  on `main` before another project requires it
  (`agentic/rules/a-sibling-is-required-at-a-tag-and-developed-through-go-work.md`, ADR-0053).
- `.toleo.yaml` — the release configuration: the twenty-one library projects as Go modules,
  `defaults.bump_on: all` (a sibling's release patches every project that requires it) and
  `exclude: [source/examples]`. `.toleo/release.yaml` is the release plan a release pull request
  carries, and each project's `CHANGELOG.md` is written by toleo.
- `.github/actions/changed-projects` — the projects a change affects, dependents included; CI
  builds only those. A project's identifier is its path relative to `source/` (`cli/core`), a file
  belongs to the project with the longest matching directory, and a require of
  `go.vipengele.org/<path>` is an edge to the project owning `<path>`. A change to
  `.github/workflows/release-tool*.yml` selects `update`, which owns those workflows. A change
  inside a nested project selects it and its dependents, not the enclosing project. Its logic is
  `detect.sh`, tested by `detect_test.sh`, which `ci-preflight.yml` runs before it selects.
- `.github/workflows/toleo*.yml` and `.github/actions/toleo` — toleo's release pipeline.
  `toleo.yml` is managed by toleo, rendered from `.toleo.yaml` by `toleo repo sync` and never edited;
  `toleo-validate.yml`, `toleo-build.yml` and `toleo-ship.yml` are this repository's own stages.
- `.github/workflows/release-tool.yml` — the reusable workflow through which a tool built on
  `go.vipengele.org/update` releases: GoReleaser over its committed config, a minisign signature over
  `checksums.txt` and a GitHub Release. A tool pins it by the commit SHA of the tag
  `source/update/vX.Y.Z`, the version of its `update` require, written `@<sha> # source/update/vX.Y.Z`,
  so a change to it reaches tools only through an `update` release.
  `release-tool-selftest.yml` is its dry run against `source/update/testdata/releasefixture`; it is
  not a merge gate (ADR-0033). This repository's own releases are toleo's.
- `docs/adr/` — architecture decision records. Read before revisiting a decision recorded there.

## Commands (run from `source/<path>`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .            # prints files gofmt would change; CI fails on any output
golangci-lint run     # v2, the version pinned in .github/workflows/ci-build.yml
go mod tidy           # the release fails when this changes go.mod or go.sum
```

From the repository root, `toleo status -v` shows what each project would release and why, and
`toleo verify` checks every `go.mod` against the release guardrails and the existing tags.

## CI

- `ci-build.yml` runs, per affected project in workspace mode (`GOWORK=off` for `source/examples`):
  `gofmt`, `golangci-lint`, `go vet`, `go build`, and `GOOS=windows go vet ./...` for a project with
  any `*_windows.go` or `*_windows_test.go` file (ADR-0019). It runs no `go mod tidy` and no check of
  a `go.mod`'s shape: a dependent may use a sibling change no tag carries yet, and the release
  proves tidiness and the guardrails (ADR-0053).
- `ci-test.yml` runs `go test -race -shuffle=on ./...` per affected project in workspace mode
  (`GOWORK=off` for `source/examples`). The
  `lydite` stage gates coverage separately, running each `.lydite/components.yml` component's suite
  itself.
  Its `test-windows` job also runs that command on `windows-latest`, for each affected project
  holding a `*_windows.go` or `*_windows_test.go` file, and is skipped when none does. It gates
  merges like the Linux job (ADR-0030). Coverage stays Linux-only.
- `ci-test.yml`'s `test-supervisor` job runs when `changed-projects` selects `daemon`:
  `SERVICETEST=1 go test -v -run '^TestSupervisor$' ./servicetest/` on `ubuntu-latest` with rootless
  podman. It fails unless the log shows `--- PASS: TestSupervisor`, since a skipped test exits 0, and
  an `always()` step removes the containers labelled `servicetest`. It gates merges through the test
  stage.
- `ci-test.yml`'s `test-postgres` job runs when `changed-projects` selects `postgres` or `postgres/telemetry`: it starts
  Postgres and PgBouncer (transaction mode, `max_prepared_statements = 0`,
  `source/postgres/testdata/pgbouncer/pgbouncer.ini`) with docker on `ubuntu-latest`, both pinned by
  digest, and runs `go test -race -shuffle=on -v ./...` in `source/postgres` with
  `POSTGRES_TEST_DIRECT_URL` and `POSTGRES_TEST_POOLED_URL` set. It fails when the log shows any
  `--- SKIP` or no `--- PASS` for one of the five database-gated tests. It then runs the same command in
  `source/postgres/telemetry` against the same containers, with the same check for its three `TestDB*`
  tests, and an `always()` step removes the containers and network labelled
  `pgtest`. `source/postgres/testdata/compose.yaml` is the local recipe for the same containers, at
  the same digests. It gates merges through the test stage.
- `ci-orchestration.yml` is rendered by `gt` from `.gt-repo.yaml`, which accepts only the
  `preflight`, `build`, `test` and `end2end` stages.
- `toleo.yml` runs only when `.toleo/release.yaml` changes: on the release pull request
  (`release-pr`: `toleo repo check` and `toleo check --release`, then `validate`) and on its merge
  to `main` (the release), and by `workflow_dispatch` from `main` to finish a partial release.
  `release-pr` is never a required check, since it never starts on an ordinary pull request.
- A change to a shared CI file (`ci-*.yml`, `toleo*.yml`, the actions, `.lydite/`, `.toleo.yaml`,
  `go.work`, `go.work.sum`) selects every project; a change that touches no project (docs, agentic
  instructions) selects none and the stages skip.
- A new project needs a component in `.lydite/components.yml`, a `gomod` entry in `.gt-repo.yaml`
  followed by `gt repo sync`, and a `use` line in `go.work`, each at its full nested directory
  (`./source/cli/core`). It resolves through `go.vipengele.org` once its `go.mod` has merged and its
  entry in vipengele/go-vanity's `configuration/registry.yaml` is merged and deployed; a release's
  announce waits up to 5 minutes for it and then stops. A new library project also needs a module
  in `.toleo.yaml` followed by `toleo repo sync`, and a `v0.0.0` tag on `main` before another
  project requires it.

## Release

A release is one or more projects, each with one tag (ADR-0001), made by toleo when the release pull
request merges to `main` (ADR-0053). The tag is `source/<path>/vX.Y.Z`, toleo's default tag form for
a module in that directory; a consumer never types it and runs
`go get go.vipengele.org/<path>@vX.Y.Z` (`go.vipengele.org/<path>/vN@vN.Y.Z` at major version N of
2 or more). The `cut-a-release` skill walks the whole sequence.

- **`toleo release`** (from a clean, up-to-date `main`; `--dry-run` first; `--yes` or `--bump`
  without a terminal) opens the release pull request: each planned project's `CHANGELOG.md`
  section, every dependent's sibling `require` and `go.sum` lines moved to the planned versions, and
  the plan `.toleo/release.yaml`. A release is always its own pull request.
- **Guardrails.** `toleo release`, `toleo check` and `toleo publish` refuse a `go.mod` with a
  `replace`, a local path, a pseudo-version, an unreleased or stale sibling, a `go` directive lower
  than a sibling's, or a major version its module path disagrees with (`major-path-mismatch`), before
  any tag exists.
- **Validate.** On the release pull request `toleo.yml` runs `toleo check --release`, then
  `toleo-validate.yml` runs `go mod tidy -diff` and `go build ./...` with `GOWORK=off` in each
  planned project.
- **Merge.** On the push to `main`, `plan` lists the pending versions, and each planned project,
  never before the siblings it requires, runs `build` (`toleo-build.yml`: `toleo init --release`,
  which sets `GOWORK=off` and serves the siblings' planned versions from a local proxy, then
  `go mod tidy -diff`, `gofmt`, `golangci-lint`, `GOOS=windows go vet` where a `*_windows.go` or
  `*_windows_test.go` file exists, `go vet`, `go build` and the suite), `tag` (the tag and a draft
  GitHub Release), `ship` (`toleo-ship.yml`, nothing to ship) and `announce`
  (`toleo publish --finalize --verify`: publishes the Release and checks the version resolves
  through `go.vipengele.org`, retrying for up to 5 minutes).
- **Recovery.** A failed build leaves the project untagged: fix it forward on `main` and open a new
  release pull request, whose plan replaces the merged one. A run that stops after `tag` is finished
  by dispatching `toleo.yml` from `main`. Do not merge a second release pull request before the
  first one's pipeline has finished.
