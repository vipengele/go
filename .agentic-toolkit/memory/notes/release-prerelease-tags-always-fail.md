---
name: release-prerelease-tags-always-fail
kind: gotcha
description: A -rc.N version is rejected by release-project.sh's validate before any tag is pushed, so the suffix handling elsewhere is dead code.
anchors:
  - path: .github/scripts/release/release-project.sh
    blob: 9c9b99e29caf
  - path: .github/scripts/release/lib.sh
    blob: d127c0abc69d
confidence: verified
---

`RELEASE_TAG_RE` (`.github/scripts/release/lib.sh:32`) still accepts an optional `-suffix`, deliberately, so the script can name the problem. The rejection is `release-project.sh:304-305`: `^v[0-9]+\.[0-9]+\.[0-9]+$` else "carries a prerelease suffix; only source/<project>/vX.Y.Z is released", run by `validate` in release.yml's `verify` job. No tag exists yet in mode `release`, so nothing is left half-released.

The `--prerelease` flag at `release-project.sh:613` tests `*-*` or `v0.*`, but the `*-*` half is unreachable; only `v0.*` gets it. To cut an rc, relax the check at `:304` and the regex's consumers first.

`verify-sibling-deps` is not involved: `release.yml` does not call it. See [[release-tag-pushed-only-after-verify]].
