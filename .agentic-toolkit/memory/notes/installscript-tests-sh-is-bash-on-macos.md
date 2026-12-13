---
name: installscript-tests-sh-is-bash-on-macos
kind: gotcha
description: On macOS /bin/sh is bash and defines SHELL when the environment lacks it, so the unset-SHELL install-script test can only run under a dash-like sh and skips elsewhere.
anchors:
  - path: source/update/installscript/script_test.go
    blob: cae0ac88f5d7
confidence: verified
---

The installscript harness runs the script under the host's `sh` with exactly `h.Env`. On macOS that `sh` is
bash (posix mode), which sets `SHELL` from the passwd entry when absent, so `install_completion` in
`install.sh.in` never reaches its "SHELL is not set" branch; on Linux CI `sh` is dash and leaves it unset.
`shSetsShell` (`source/update/installscript/script_test.go:430`) probes with an empty-environment run of the
same sh and the warning test skips when it reports a value (`:445`).
