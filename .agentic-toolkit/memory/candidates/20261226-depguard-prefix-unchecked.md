---
about: "depguard prefix-match claim not re-checked"
saw:
  - source/daemon/.golangci.yml
  - source/update/.golangci.yml
targets: depguard-pkg-entries-match-by-prefix
verdict: unchecked
---

The task planned a library and did not run golangci-lint, so the matching behaviour was not reproduced.
