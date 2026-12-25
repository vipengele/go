---
name: untagged-sibling-require-fails-even-in-workspace-mode
kind: gotcha
description: A sibling required at a version with no tag fails every go command even with go.work listing the sibling, unless go.work replaces that exact version; a replace without a version is refused.
anchors:
  - path: .agentic-toolkit/definitions/rules/a-sibling-is-required-at-a-tag-and-developed-through-go-work.md
    blob: 9dcab245d147
  - path: docs/adr/0053-projects-are-released-by-toleo.md
    blob: 03bc5e061b32
  - path: go.work
    blob: 7d35f313db7a
confidence: suspect
---

The rule (`.agentic-toolkit/definitions/rules/a-sibling-is-required-at-a-tag-and-developed-through-go-work.md:22-24`) and ADR-0053 (`docs/adr/0053-projects-are-released-by-toleo.md:28-31`, `:105`) state the policy: the go command fetches a required version even in workspace mode, so a new sibling needs a hand-pushed `source/<p>/v0.0.0` tag on `main` before anything requires it.

The exception is a versioned `replace` in `go.work`: `go.vipengele.org/x v0.1.2 => ./source/x` resolves that version to the checkout whether or not its tag exists. `go.work:55` onwards holds such entries; the release pull request writes them (rule file `:27-29`), so leave them.

Observed by explorers, not re-run by the curator:

- With `go.vipengele.org/httpserver v0.0.0` required before its tag existed, `go build ./...` failed with `unknown revision source/httpserver/v0.0.0` in every dependent, although `go.work` listed the sibling.
- A `go.work` replace without a version (`go.vipengele.org/x => ./source/x`) is refused: `workspace module ... is replaced at all versions`.
- The default module proxy caches the miss for a short while after the tag is pushed; `GOPROXY=direct GONOSUMDB=go.vipengele.org` resolves it at once.
