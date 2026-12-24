---
about: "agtk code-review fails in a freshly added worktree until the gitignored lock.yaml exists there"
saw:
  - .agentic-toolkit/.gitignore
  - .agentic-toolkit/manifest.yaml
---

`.agentic-toolkit/.gitignore` ignores `/lock.yaml`, so `git worktree add` creates a worktree with no
lockfile. `agtk code-review run` there stops with "source not pinned in lockfile" for every stack
`.agentic-toolkit/manifest.yaml` names, after `explain` has succeeded. Running `agtk sync` in the
worktree, or copying a sibling worktree's `lock.yaml`, lets the review run.
