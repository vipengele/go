---
name: release-sibling-check-is-scoped-to-the-released-project
kind: invariant
description: ci-build runs verify-sibling-deps over every project on each PR, while a release validates only source/<project>/go.mod from release-project.sh, so an unreleased sibling elsewhere never blocks a release.
anchors:
  - path: .github/scripts/release/release-project.sh
    blob: 9c9b99e29caf
  - path: .github/workflows/ci-build.yml
    blob: b060dab2fe5a
confidence: verified
---

`ci-build.yml:52` uses `./.github/actions/verify-sibling-deps` repo-wide. The release path does not call that action: it runs the project-scoped check in `release-project.sh` (module path, any `replace`, pseudo-version or untagged sibling), listing tags from origin with `git ls-remote` (`:344-345`, `lib.sh:112-114`), never local refs. A `replace => ../sibling` is honoured by a `GOWORK=off` build of the main module but ignored by every consumer, so building cannot detect it; the explicit check (`:308-337`) does. Both CI and release set `GOWORK: "off"` (`ci-build.yml:39`, `release.yml:88`). `go mod tidy` without the replaces (`:479-489`) is the proof that the released sibling holds the API used.
