---
name: svc-exit-code-only-from-execute
kind: gotcha
description: Under x/sys/windows/svc a service-specific exit code reaches the SCM only through Execute's return value; a Stopped status the handler sends reports exit 0 and the SCM skips the recovery restart.
anchors:
  - path: source/daemon/windows_service_windows.go
    blob: dce0bfacd098
confidence: verified
---

`svcHandler.Execute` returns `(code != 0, code)` (`source/daemon/windows_service_windows.go:59`) and never reports Stopped itself (`:33-34`): svc sends handler statuses with exit code 0 and sends Stopped with Execute's code only after it returns. Code 0 is NO_ERROR whatever `svcSpecificEC` says; non-zero with the flag is ERROR_SERVICE_SPECIFIC_ERROR carrying the code, which the driver's `stopped` reads back. Sending Stopped early would read as a clean stop and the SCM would not relaunch a requested restart. See [[windows-service-driver-reaches-scm-only-through-the-seam]].
