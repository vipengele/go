---
about: "toleo plans v0.1.0 for a new project that has no tag at all, so the v0.0.0 tag is needed only before a sibling requires the project"
saw:
  - .toleo/release.yaml
  - source/httpserver/openapi/CHANGELOG.md
---

Release PR #836 plans `source/filestore/s3` and `source/httpserver/openapi` as `none -> v0.1.0` (level 3,
reason changed), with no v0.0.0 tag (`git ls-remote --tags origin` lists only v0.1.0 for both). `source/host`,
which had v0.0.0, went to v0.1.0; `source/ai/agent/core`, v0.0.0 with no feature since, went to v0.0.1.
