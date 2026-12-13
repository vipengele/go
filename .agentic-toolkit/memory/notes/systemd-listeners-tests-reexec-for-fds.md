---
name: systemd-listeners-tests-reexec-for-fds
kind: gotcha
description: systemd.Listeners closes the inherited descriptors it adopts, so its success path is tested in a re-exec'd child with ExtraFiles, never in-process, and is absent from the parent's coverage.
anchors:
  - path: source/daemon/systemd/listeners.go
    blob: 2c4a905830f4
  - path: source/daemon/systemd/listeners_test.go
    blob: 6a645d18af15
confidence: verified
---

`Listeners` wraps each LISTEN_FDS descriptor with `net.FileListener` (which dups it) and closes the original. Feeding it a `(*net.TCPListener).File().Fd()` in-process leaves the test's `*os.File` owning a number already closed, so its later Close can hit a reused descriptor: a flaky double close. `source/daemon/systemd/listeners_test.go:308-313` therefore re-runs the test binary with `-test.run=^TestListenersChild$` and the sockets in `cmd.ExtraFiles` (fds 3 and up, as systemd passes them). The child is gated on `VIPENGELE_SYSTEMD_TEST_CHILD` (`:293`) with addresses in `VIPENGELE_SYSTEMD_TEST_ADDRS` (`:296`), and counts sockets in /proc/self/fd to catch leaks. The adopt success path therefore does not show in the parent's coverage profile.
