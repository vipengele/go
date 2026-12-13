---
name: release-tag-pushed-only-after-verify
kind: invariant
description: "release.yml has no tag trigger: verify validates and tests the sha, only then does the tag job push the tag, and a hand-pushed tag releases nothing."
anchors:
  - path: .github/workflows/release.yml
    blob: bd31587f0e5f
  - path: .github/scripts/release/release-project.sh
    blob: 9c9b99e29caf
confidence: verified
---

`release.yml` is `workflow_call` (from `auto-release.yml`) plus `workflow_dispatch`; there is no `push: tags` trigger, and its header (`release.yml:3-9`) says a tag pushed by hand releases nothing, because a tag pushed with GITHUB_TOKEN starts no workflow (ADR-0016, ADR-0037).

Job order: `verify` (`:91`) -> `tag` (`:198`, `needs: verify`, only when mode is `release` and not a dry run) -> `announce` (`:241`). Everything that can fail runs in `verify` before a tag exists: notes file at the commit (`release-project.sh:300-302`), no prerelease suffix (`:304-305`, see [[release-prerelease-tags-always-fail]]), the tag must not already exist on origin, and the vanity Worker must answer `?go-get=1` for the project (`:393-394`). A project whose go.mod `publish-vanity-modules` has not yet published therefore fails in `verify`, not after tagging; re-run once that workflow has run.

A tag pushed but not announced is finished by dispatching `release.yml` with `tag:` (mode `finish`) or by the next auto-release sweep.
