---
name: asset-template-has-no-literal-brace
kind: gotcha
description: update's asset template language cannot hold a literal brace, Render and the goreleaser functions accept different languages, and goreleaser's format must equal Config.AssetExt.
anchors:
  - path: source/update/asset/asset.go
    blob: 52bde39301db
  - path: source/update/config.go
    blob: 68da61105f87
confidence: verified
---

- Every `{` in a template opens a placeholder (`parse`, `source/update/asset/asset.go:143`), so `{{name}}`
  is the unknown placeholder `{name` and `a{` is unclosed. Only the binary name inlined into a goreleaser
  `name_template` can hold a brace; `writeLiteral` (`asset.go:279`) escapes each `{` on its own as
  `{{ "{" }}`, since escaping the pair `{{` would let a name ending in `{` before `{{ .Os }}` open a broken action.
- `asset.Render` accepts `{ext}` anywhere; `GoReleaserArchive` only as the trailing `.{ext}` and otherwise
  returns `ErrMisplacedExt` (`asset.go:38`, `:269`); `GoReleaserChecksum` rejects any `{ext}` (`:178`).
- goreleaser's archive `format` must equal `Config.AssetExt`, or the published name differs from what
  `Config.Select` looks for. A template with no `{ext}` passes through unchanged, which suits `format: binary` only.
