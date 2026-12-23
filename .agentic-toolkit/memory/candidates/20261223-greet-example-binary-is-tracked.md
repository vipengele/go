---
about: "go build ./... in source/examples/greet overwrites a tracked binary"
saw:
  - "Building the example left source/examples/greet/greet modified in git status"
---

`source/examples/greet/greet` is committed, so `go build ./...` run in `source/examples/greet` rewrites it
and dirties the worktree. Restore it with `git restore source/examples/greet/greet`.
