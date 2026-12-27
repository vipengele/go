---
name: cut-a-release
description: >-
  Use this skill when the user asks to release, publish, cut or tag a version of
  a project in this repo (e.g. "release commons", "cut a patch of cli/core").
  Covers running `toleo release` (dry run first), reviewing and merging the
  release pull request, and following or finishing the toleo pipeline.
---

# Cut a release

Every project under `source/` is released by toleo (ADR-0053), except those the `exclude` list of
`.toleo.yaml` names: leave that list as it is, since a tag is permanent. Its pipeline creates the tag `source/<path>/vX.Y.Z`; nobody pushes a release tag by hand. A release is its own
pull request, opened by `toleo release` and carrying nothing else.

## 1 — Start from an up-to-date `main`

`toleo release` needs `main` checked out, clean and level with `origin`, with tags and full history.

```bash
git switch main && git pull --ff-only origin main
git fetch --tags origin
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then git fetch --unshallow origin; fi
git status --porcelain   # must print nothing
toleo status -v          # what each project would release, and why
```

## 2 — Dry run

`toleo release --dry-run` prints the plan, diffs, commit and pull request and changes nothing. Check
the versions: with `bump_on: all` a sibling's release patches every dependent. A guardrail failure
names the `go.mod` and the guardrail; fix it in an ordinary pull request first. A new major version
moves the module path (see the `module-path-matches-the-vanity-map` rule): stop and confirm with the user.

## 3 — Open the release pull request

On a terminal `toleo release` asks for selections, versions and notes. In an agent session pass the
answers: `--yes` accepts every suggestion, `--bump source/commons=minor,source/cli/core=v0.5.0` sets
versions and `--skip source/jsonschema` leaves projects out (projects are named by directory, as in
`.toleo.yaml`).

## 4 — Review and merge

Review the `CHANGELOG.md` sections, the dependents' `require`/`go.sum` moves and
`.toleo/release.yaml`; `toleo.yml` and `toleo-validate.yml` check the plan on the pull request.
Merging is the release and a tag is permanent, so merge only on the user's say-so, onto an up-to-date base (a
plan merged onto a stale base fails with `drift`).

## 5 — Follow the pipeline

The merge starts `toleo.yml` on `main` (plan, then per project: build, tag, ship, announce).

- A build fails: that project is untagged. Fix forward on `main`, then run this skill again; the new
  plan replaces the merged one.
- A run stops after `tag` (a draft Release, or an announce that timed out because go-vanity has no
  deployed entry): once the cause is fixed, `gh workflow run toleo.yml --ref main` finishes every
  unfinished version.
- Do not merge a second release pull request until the first one's pipeline has finished.
