---
description: Every go.mod and go.work names a full patch release in its go directive, at or above the latest security patch.
---

# The `go` directive names a patched release

CI installs exactly the toolchain a project's `go` directive names (`actions/setup-go` reads it), and
`go 1.27` means 1.27.0, which still carries every standard-library vulnerability fixed in later
patches; `govulncheck` in lydite reports each. Write the full version (`go 1.27.2`) in every
project's `go.mod` at any depth and in `go.work`, and raise it when a standard-library advisory is
fixed in a newer patch (a `govulncheck` finding on `stdlib` names the version to use).

All directives name the same release. Change them together with
`.github/scripts/set-go-version.sh <version>`; CI preflight runs `set-go-version.sh --check`, which
fails on any directive that differs from `go.work`'s. `go mod init` writes the local toolchain's
version, which may be older than the latest patch: check `https://go.dev/dl/?mode=json` first.
