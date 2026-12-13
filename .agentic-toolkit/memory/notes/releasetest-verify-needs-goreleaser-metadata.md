---
name: releasetest-verify-needs-goreleaser-metadata
kind: gotcha
description: releasetest.Verify reads dist/artifacts.json for built platforms and dist/metadata.json for the tag, so any artifact handed to it must carry those GoReleaser bookkeeping files besides the release assets.
anchors:
  - path: source/update/internal/releasetest/verify.go
    blob: d25288a2aa79
  - path: source/update/internal/releasetest/doc.go
    blob: d2123eee26bf
  - path: .github/workflows/release-tool.yml
    blob: a139b3e3d74f
confidence: verified
---

`Verify` takes the platforms from the `"Binary"` entries of `artifacts.json` (`source/update/internal/releasetest/verify.go:30,139`), not from checksum names, so an archive GoReleaser named differently from what `Config.Select` renders cannot hide (rationale in `doc.go:21`). It checks the tag against `metadata.json` (`verify.go:125`): the default asset template has no `{tag}`, and a `--snapshot` build records the latest git tag there, not the intended one.

`release-tool.yml` therefore uploads every top-level dist file in the `release-dist` artifact (`:259-287`) and its publish step skips `artifacts.json`, `metadata.json`, `config.yaml` and `CHANGELOG.md` when choosing assets (`:324`). `Verify` refuses an `AllowUnsigned` Config with `ErrUnsigned` (`verify.go:78`). See [[release-tool-key-must-be-git-excluded]].
