---
about: "set-go-version_test.sh fails 3 of its cases when run as root, with nothing wrong in the script"
saw:
  - .github/scripts/set-go-version_test.sh
---

The cases for a go.mod that is not writable and a source/ that cannot be listed rely on file
permissions, which root ignores, so the script under test exits 0 where 2 is expected. Run as an
unprivileged user on a copy of the tree, all 42 cases pass.
