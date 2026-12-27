---
about: "recheck of untagged-sibling-require-fails-even-in-workspace-mode"
saw:
  - .gt-repo.yaml
targets: untagged-sibling-require-fails-even-in-workspace-mode
verdict: unchecked
---

go.work still holds versioned replace lines; no build was run to reproduce the fetch failure.
