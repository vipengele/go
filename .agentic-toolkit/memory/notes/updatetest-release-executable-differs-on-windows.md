---
name: updatetest-release-executable-differs-on-windows
kind: gotcha
description: updatetest.NewRelease packs ReleaseExecutable, a shell script off Windows but a Go program built at test time on Windows, so tests comparing installed bytes must use ReleaseExecutable, never ReleaseBinary.
anchors:
  - path: source/update/updatetest/server.go
    blob: a4df1f3aa377
  - path: source/update/updatetest/program.go
    blob: 7f567d54a14a
  - path: source/update/updatetest/program_internal_test.go
    blob: e26ae266ad79
confidence: verified
---

`NewRelease` (`source/update/updatetest/server.go:58`) builds the archive for `runtime.GOOS`: `asset.DefaultExtFor` picks zip on Windows and tar.gz elsewhere, and the entry is named by `binaryFileName` (`.exe` on Windows, `:79`). Its body is `ReleaseExecutable(t, tag)` (`:120`): off Windows the `#!/bin/sh` script `ReleaseBinary`, on Windows a Go program built per call with the go command in a temp dir with `GOWORK=off` and `-trimpath` (`source/update/updatetest/program.go:50-52`), because a script cannot run there and `Apply` always runs the staged binary with `version --json`.

So a test that checks installed bytes must compare against `ReleaseExecutable(t, tag)`, not `ReleaseBinary`, or it fails on the Windows runner. A test that pins `GOOS="windows"` with `AssetExt` unset now resolves zip; tests that need tar.gz set `AssetExt` explicitly. The Windows branch is exercised on Linux through the unexported `releaseExecutable(t, tag, goos, goarch)` (`server.go:128`, `program_internal_test.go`). Execing the result is subject to [[staged-binary-exec-needs-closed-write-descriptor]].
