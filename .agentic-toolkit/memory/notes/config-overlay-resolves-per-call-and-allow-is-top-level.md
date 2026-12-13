---
name: config-overlay-resolves-per-call-and-allow-is-top-level
kind: gotcha
description: The config command resolves the overlay path afresh on every call, so show can name a different path than the hook loaded; FileProvider.Allow checks top-level Schema keys only.
anchors:
  - path: source/cli/core/command/config/config.go
    blob: 74e086fedc2a
  - path: source/cli/core/command/config/show.go
    blob: ddb0747fde67
  - path: source/cli/core/command/config/validate.go
    blob: f7ad41a42ed1
  - path: source/config/file.go
    blob: 46d23137f364
confidence: verified
---

- `Options.overlay` (`command/config/config.go:121-125`) calls `Options.Overlay` each time; `OverlayPath`
  (`:100`), `show` (`show.go:71`) and `validate` (`validate.go:30`) each resolve it again after the
  pre-run hook's load. A resolver that is not deterministic within one execution can make `show` name a
  path other than the one the hook loaded.
- `FileProvider.settable` admits "the Schema key of a top-level field" (`source/config/file.go:159`) and
  is applied in `fileLoader.pair` (`:329`), so keys inside collection elements and map keys are never
  checked against the allow-list; the collection's own key governs them.
See [[overlay-unknown-key-fails-before-the-allow-list]].
