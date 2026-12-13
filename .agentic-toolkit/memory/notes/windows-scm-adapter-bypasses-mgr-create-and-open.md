---
name: windows-scm-adapter-bypasses-mgr-create-and-open
kind: gotcha
description: The Windows SCM adapter calls windows.CreateService itself because mgr.Mgr.CreateService quotes the path again, and opens services query-only for Status because mgr asks for ALL_ACCESS.
anchors:
  - path: source/daemon/service/scm_windows.go
    blob: 2aaab5a13683
  - path: source/daemon/service/windows.go
    blob: 3144b17c645c
confidence: verified
---

The driver builds the full command line with `windowsEscapeArg` (`source/daemon/service/windows.go:246`) and passes it as `BinaryPathName`; `mgr.Mgr.CreateService` would quote it a second time, so `windowsSCMManager.create` calls `windows.CreateService` directly (`scm_windows.go:93-130`) and writes Description, SID type and delayed start through `UpdateConfig` afterwards (`:137`), deleting the service if that fails. Because `UpdateConfig` rewrites those fields, re-install is read-modify-write (`windows.go:476` `register`).

`mgr.Connect`/`OpenService` ask for ALL_ACCESS, which an unelevated process is denied, so Status uses `scmQuery` (`windows.go:111`): `SC_MANAGER_CONNECT` and `SERVICE_QUERY_CONFIG|SERVICE_QUERY_STATUS` (`scm_windows.go:59,86`).
