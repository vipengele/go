---
name: release-verify-needs-the-vanity-worker-to-list-the-project
kind: gotcha
description: Releasing a project whose go.mod publish-vanity-modules has not yet published fails verify after RELEASE_WORKER_TIMEOUT (300s) with no tag pushed; the announce proxy check fails after the tag exists.
anchors:
  - path: .github/scripts/release/release-project.sh
    blob: 9c9b99e29caf
confidence: verified
---

`worker_answers` (`release-project.sh:159-164`) polls `<base>/<project>?go-get=1` for up to `RELEASE_WORKER_TIMEOUT` (default 300, `:114`) and `release_die`s at `:393-394` telling the operator to check `publish-vanity-modules` and re-run. The Worker learns projects from R2 `modules.json`, written when a go.mod merges to main (ADR-0016), so a release PR for a brand-new project can merge before that run finishes. This fails in `verify`, before any tag exists, so re-running is safe.

The later `announce` step runs `GOPROXY=https://proxy.golang.org go list -m <module>@<version>` (`:591`); its failure comes after the tag is pushed. See [[release-tag-pushed-only-after-verify]] and [[release-v2-tags-fail-announce]].
