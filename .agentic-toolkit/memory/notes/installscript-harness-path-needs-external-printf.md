---
name: installscript-harness-path-needs-external-printf
kind: gotcha
description: installscript shell tests run under a PATH of symlinks to the scriptTools list, so any new external command in the script or completion snippet needs an entry there; printf is on it because find -exec runs the external one.
anchors:
  - path: source/update/installscript/harness_test.go
    blob: 83e34cb42b2b
  - path: source/update/installscript/extract-archive.sh.in
    blob: e8b90ddcf999
confidence: verified
---

`scriptTools` (`harness_test.go:169-174`) lists every external command the script and `completioninstall.Snippet` run. The harness PATH holds symlinks to exactly those plus one downloader and one hasher (`:299-305`). `extract-archive.sh.in:4` runs `find ... -exec printf .`, which is the external printf, not the builtin. A command missing from the list makes every shell test fail with "not found". `brew` is deliberately absent so the zsh target never depends on the host.
