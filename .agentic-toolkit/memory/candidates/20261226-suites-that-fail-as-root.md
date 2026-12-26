---
about: "set-go-version_test.sh and the source/update suite fail when run as root, as a cloud container does, and pass as a normal user"
saw:
  - .github/scripts/set-go-version_test.sh
  - source/update/installscript/harness_test.go
---

`.github/scripts/set-go-version_test.sh` takes permissions away with `chmod a-w` and `chmod 000` and expects a
failure; root ignores both, so 3 of its 42 checks fail, on `main` as well. The `TestScript*` tests of
`source/update` fail as root with "script exited 127"; the cause was not found. Both pass in full on the same
code copied to a directory owned by `nobody` and run as that user, so check that way before suspecting a change.
