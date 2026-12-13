---
name: semgrep-blocks-non-constant-exec-program
kind: gotcha
description: lydite's semgrep gate blocks exec.CommandContext with a non-constant program even under a justified gosec G204 nosec, so every call site uses a constant program.
anchors:
  - path: source/daemon/service/systemd.go
    blob: c11466aa178e
  - path: source/daemon/servicetest/podman.go
    blob: 0ba43be6eeaf
confidence: suspect
---

Reported by an earlier session from the CI artifact `lydite-reports-scan` (scan/semgrep.log); not
re-run here. A gosec G204 `#nosec` satisfies gosec only; semgrep's
`go.lang.security.audit.dangerous-exec-command` is reported as blocking and fires on
`exec.CommandContext(ctx, <variable>, ...)`. The pattern that passes both is a constant program at each
call site plus a justified `#nosec G204 -- reason` for the variable arguments: `source/daemon/service/systemd.go:30-34`
(`systemctl`, `launchctl`, `id` as three separate constant calls) and
`source/daemon/servicetest/podman.go:101-103` (`"sudo"` with constant `podman` as first arg, or `"podman"`).

Locally `lydite scan` reports semgrep as crashed when semgrep is not installed; the CI artifact holds the real finding.
