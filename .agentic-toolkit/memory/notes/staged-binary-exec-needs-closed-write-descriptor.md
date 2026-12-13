---
name: staged-binary-exec-needs-closed-write-descriptor
kind: gotcha
description: Executing a staged update binary needs its write descriptor closed first (ETXTBSY), and tests that exec one must not run in parallel.
anchors:
  - path: source/update/extract.go
    blob: bf72ed96a4df
  - path: source/update/preflight.go
    blob: 78edb132cdfc
  - path: source/update/extract_unix_test.go
    blob: 6e59812fb800
confidence: verified
---

`Extract` returns a `*Staged` with its `os.CreateTemp` write descriptor still open, and Linux fails an
`execve` of a file open for writing with `ETXTBSY`. `Staged.closeFile` (`source/update/extract.go:73`)
closes it without settling, so `Discard` still removes the file and `Keep` still works (`:53`, `:64`
settle themselves). `CheckStaged` calls `closeFile` before running the binary
(`source/update/preflight.go:92`). `TestStagedRunsAfterCloseFile`
(`source/update/extract_unix_test.go:39`) fails with "text file busy" if that is removed.

A process forked by any concurrently running test inherits every descriptor open at that instant until it
execs, so a parallel test can hold another's staged file open for writing and make its exec fail
intermittently even after `closeFile`. Hence every test that execs a staged file is non-parallel (that test,
the real-exec tests in `preflight_unix_test.go`, the real-install tests in `source/update/updatecmd/updatecmd_test.go`).
