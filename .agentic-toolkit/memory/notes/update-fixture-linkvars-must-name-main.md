---
name: update-fixture-linkvars-must-name-main
kind: gotcha
description: "A tool built inside the update module cannot use goreleaser.Render's default LinkVars, which name cli/core/buildinfo: the -X flags silently set nothing, so the release fixture uses main.version/commit/date."
anchors:
  - path: source/update/goreleaser/render.go
    blob: 190173cf8af9
  - path: source/update/internal/releasetest/fixture.go
    blob: 71a29b3e0752
  - path: source/update/testdata/releasefixture/main.go
    blob: 33f2e1b7d7bc
  - path: source/update/.golangci.yml
    blob: d61038215911
confidence: verified
---

The default link variables name `go.vipengele.org/cli/core/buildinfo.*` (`source/update/goreleaser/render.go:18-20,48`). The linker ignores `-X` for a symbol that is not linked, so a binary not importing buildinfo builds fine and keeps its default version. update may not import cli/core (depguard `core-stays-out`, `source/update/.golangci.yml:10`), so the fixture `source/update/testdata/releasefixture/main.go:8-11` declares its own `version`, `commit`, `date` and `fixture.go:49` passes `LinkVars{Version: "main.version", ...}`. See [[goreleaser-template-expansion-per-field]].
