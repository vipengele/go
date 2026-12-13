---
name: installscript-renderers-resolve-their-own-goos
kind: gotcha
description: installscript renderers set GOOS from the script's own platform when the Config names none, because AssetExt defaults from GOOS and the sh script refuses zip.
anchors:
  - path: source/update/installscript/render.go
    blob: c1c3ff87f476
  - path: source/update/asset/asset.go
    blob: 52bde39301db
confidence: verified
---

`resolve(cfg, goos)` (`source/update/installscript/render.go:184`) sets `cfg.GOOS` on a copy only when empty, then calls `Config.Resolved`; its doc comment says a renderer never reads the host's GOOS, only the defaults of the system its script runs on. `asset.DefaultExtFor(goos)` (`source/update/asset/asset.go:64`) is `zip` for windows and `tar.gz` otherwise, and the sh script refuses zip, so resolving with the host GOOS would make the rendered script depend on the machine that renders it. A test that needs a particular default must set `Config.GOOS` explicitly.
