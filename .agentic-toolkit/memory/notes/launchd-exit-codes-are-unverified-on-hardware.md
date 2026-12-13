---
name: launchd-exit-codes-are-unverified-on-hardware
kind: gotcha
description: The launchd driver's launchctl exit codes and print formats come from public reports and transcribed fixtures, never a Mac, so a launchctl output change is caught only on real hardware.
anchors:
  - path: source/daemon/service/launchd.go
    blob: 8d5c820e29b2
  - path: source/daemon/service/launchd_status.go
    blob: 1c3a3400c152
  - path: source/daemon/service/testdata/launchd/README.md
    blob: d3e2996566d1
confidence: verified
---

The driver tells launchctl results apart by exit code, never stderr text: 113 (`launchctlNotFound`, `source/daemon/service/launchd.go:26`) and 3 (ESRCH) both mean the domain does not hold the job, through the single helper `notLoaded` (`launchd.go:187`), which every check must use. A check accepting only 113 would disagree with `bootout` on releases answering 3. A bootstrap racing an unfinished bootout fails with 5, which is why Install polls `waitUnloaded` (`launchd.go:222`) first.

`launchctl print` is parsed by brace depth, reading only `key = value` lines directly inside the target block (`parseLaunchdPrint`, `launchd_status.go:151`), so `state`/`pid` in nested blocks never count; `launchdDisabled` (`:205`) accepts both `disabled|enabled` and `true|false`. Restarts are `runs - 1` only when the last run failed (`launchd_status.go:104-107`), keeping the rule in [[systemd-status-clean-exit-restart-is-starting]].

None of this is checked on hardware: fixtures are transcribed (`source/daemon/service/testdata/launchd/README.md`) and CI has no macOS runner.
