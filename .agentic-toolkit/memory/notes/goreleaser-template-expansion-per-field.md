---
name: goreleaser-template-expansion-per-field
kind: gotcha
description: GoReleaser expands some config fields as templates and others not, so update/goreleaser escapes '{' and '$' only in templated fields; .Version drops the v, so ldflags use .Tag.
anchors:
  - path: source/update/goreleaser/render.go
    blob: 190173cf8af9
  - path: source/update/goreleaser/goreleaser.yaml.in
    blob: fb17340b28eb
  - path: source/update/goreleaser/roundtrip_test.go
    blob: 594563df2966
  - path: docs/adr/0032-a-tool-renders-its-goreleaser-config-from-its-update-config.md
    blob: 1563ffa0b4dc
confidence: suspect
---

`templateLiteral` (`source/update/goreleaser/render.go:409`) rewrites each `{` and `$` into a template action that writes it, because a `{` could open an action and `$` is expanded as an environment variable in the fields of a `signs` block before the template runs (its doc comment, `render.go:406-408`). The per-field claims below come from the explorer's reading of upstream GoReleaser and were not re-checked:

- `builds[].binary` and `ldflags` go through text/template; `signs[].args` and `signature` go through `os.Expand` then text/template; `main`, `dir` and `project_name` are not templated.
- `{{ .Version }}` is the tag without its leading `v`; a binary linked with it fails `cli/spec/version.IsRelease` and never updates itself, so the ldflags use `{{ .Tag }}` (ADR-0032).
- With `formats: [binary]` GoReleaser appends `.exe` to the asset name on windows, so a raw-binary AssetTemplate cannot target windows: `ErrRawWindowsAsset` (`render.go:144`). An archive is named `<name>.<format>`, so each format equals `AssetExt`.
- `roundtrip_test.go` reproduces this naming to check the rendered config against `Config.Select`.
