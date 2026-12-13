---
name: project-directory-holds-no-other-go-mod
kind: invariant
description: changed-projects and verify-sibling-deps fail when any go.mod under source/ sits inside another project's directory, a testdata fixture module included.
anchors:
  - path: .github/actions/changed-projects/action.yml
    blob: fb9311452520
  - path: .github/actions/verify-sibling-deps/verify.sh
    blob: 01201a8c8ce2
confidence: verified
---

Go leaves a nested module out of the enclosing module's `./...`, while changed-projects gives a changed file to the project with the longest matching directory, so two modules in one tree would be selected and tested inconsistently. Both checks compare every pair of `go.mod` paths with `[[ "$inner" != "$outer" && "$inner" == "${outer%/go.mod}/"* ]]` (`.github/actions/changed-projects/action.yml:71`, `.github/actions/verify-sibling-deps/verify.sh:54`); the trailing `/` keeps `source/ab` out of `source/a`.

Consequences: the directory above a group of projects (`source/cli`) holds no `go.mod`, and a fixture module under a project's `testdata/` fails the check too, because the scan covers every `go.mod` under `source/`.
