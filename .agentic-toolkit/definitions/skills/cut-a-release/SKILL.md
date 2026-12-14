---
name: cut-a-release
description: >-
  Use this skill when the user asks to release, publish, cut or tag a version of
  a project in this repo (e.g. "release commons", "cut a patch of cli/core").
  Covers running `toleo release` (dry run first), reviewing and merging the
  release pull request, and following or finishing the toleo pipeline.
---

# Cut a release

Every project under `source/` except `source/examples` is released by toleo (ADR-0053). The tag is
`source/<path>/vX.Y.Z`, and toleo's pipeline creates it; nobody pushes a release tag by hand. A
release is always its own pull request, opened by `toleo release` and carrying nothing else.

## 1 — Start from an up-to-date `main`

`toleo release` resets its release branch from the base branch, which must be checked out, clean and
up to date with `origin`. toleo reads tags and history, so a shallow clone gets them first.

```bash
git switch main && git pull --ff-only origin main
git fetch --tags origin
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then git fetch --unshallow origin; fi
git status --porcelain   # must print nothing
toleo status -v          # what each project would release, and why
```

## 2 — Dry run

```bash
toleo release --dry-run
```

It prints the plan, every file diff, the commit and the pull request, and changes nothing. Check the
versions: with `defaults.bump_on: all` a sibling's release patches every project that requires it. A
`guard` failure names the `go.mod` and the guardrail (`replace-directive`, `pseudo-version`,
`unreleased-dependency`, `stale-dependency`, `major-path-mismatch`, ...); fix it in an ordinary pull
request first. A major version of 2 or above moves the module path
(`agentic/rules/module-path-matches-the-vanity-map.md`): stop and confirm with the user.

## 3 — Open the release pull request

On a terminal `toleo release` asks for each selection, version and notes text. Without one (an agent
session), pass the answers: `--yes` accepts every suggestion, `--bump` sets versions and `--skip`
leaves projects out.

```bash
toleo release --yes
toleo release --yes --bump source/commons=minor,source/cli/core=v0.5.0 --skip source/jsonschema
```

`--bump` and `--skip` name a project by its directory, as `.toleo.yaml` lists it.

## 4 — Review and merge

The pull request holds each planned project's `CHANGELOG.md` section, the dependents' `require`s
moved to the planned versions with their `go.sum` lines, and `.toleo/release.yaml`. `toleo.yml`
runs `toleo check --release` on it and `toleo-validate.yml` runs `go mod tidy -diff` and `go build`
with `GOWORK=off` for each planned project. Merging is the release and a tag is permanent, so
merge only on the user's say-so, and only onto an up-to-date base: a plan merged onto a stale base
fails with `drift`.

## 5 — Follow the pipeline

The merge starts `toleo.yml` on `main`: `plan` lists the pending versions, then for each project, a
sibling before its dependents, `build` (`toleo-build.yml`: tidy, lint, vet, build and test with
`GOWORK=off`), `tag`, `ship` and `announce`, which publishes the GitHub Release and verifies the
version resolves through `go.vipengele.org`.

- **A build fails.** That project is not tagged. Fix it forward on `main`, then run this skill again;
  the new plan replaces the merged one.
- **A run stops after `tag`** (a draft Release, or an announce that timed out because go-vanity has
  no deployed registry entry for the project). Once the cause is fixed, run `toleo.yml` from `main`
  with `workflow_dispatch` (`gh workflow run toleo.yml --ref main`); it finishes every unfinished
  version.
- Do not merge a second release pull request until the pipeline of the first has finished.
