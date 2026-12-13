---
name: depguard-pkg-entries-match-by-prefix
kind: gotcha
description: A depguard deny pkg entry matches by import-path prefix and takes /** literally, so a pkg ending in /** denies nothing; globs belong in files:.
anchors:
  - path: source/daemon/.golangci.yml
    blob: 4017b2da3f36
  - path: source/update/.golangci.yml
    blob: d61038215911
confidence: suspect
---

In golangci-lint v2's depguard, `deny: - pkg: X` matches every import path starting with `X`; `*` and `**` in `pkg` are not globs, so `pkg: go.vipengele.org/cli/core/**` matches no real import and an import of `go.vipengele.org/cli/core` passes lint. The explorer reproduced this by adding such an import under `source/daemon/daemoncmd` with the `/**` entry in place; the curator did not re-run it.

Both projects therefore write the entry without a glob: `source/daemon/.golangci.yml:17` and `source/update/.golangci.yml:14` (`pkg: go.vipengele.org/cli/core`), which is what enforces each project's ban on cli/core. Globs belong in `files:`; an `allow:` entry ending in `$` is an exact match (used in `source/daemon/.golangci.yml` so the root package's external tests can import their own package under a `go.vipengele.org/` deny).
