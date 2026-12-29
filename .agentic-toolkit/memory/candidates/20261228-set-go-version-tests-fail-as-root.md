---
about: "Three cases of set-go-version_test.sh fail when it runs as root"
saw:
  - .github/scripts/set-go-version_test.sh
---

The cases of `.github/scripts/set-go-version_test.sh` for an unwritable `go.mod` and an unlistable
`source/` remove permissions that root ignores, so run as root the script reports 39 of 42. As any other
user it reports 42 of 42. A cloud session runs as root: rerun it as another user before reading the
failure as a defect.
