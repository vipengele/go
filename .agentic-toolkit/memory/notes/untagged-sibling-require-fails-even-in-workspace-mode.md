---
name: untagged-sibling-require-fails-even-in-workspace-mode
kind: gotcha
description: A sibling required at a version with no tag fails every go command even with go.work listing the sibling, a go.work replace of it is refused, and the module proxy briefly caches the miss after the tag is pushed.
anchors:
  - path: .agentic-toolkit/definitions/rules/a-sibling-is-required-at-a-tag-and-developed-through-go-work.md
    blob: 6a4e1c9c237b
  - path: docs/adr/0053-projects-are-released-by-toleo.md
    blob: 841b94cc551d
  - path: go.work
    blob: 470c2dd6f58e
confidence: suspect
---

The rule (`.agentic-toolkit/definitions/rules/a-sibling-is-required-at-a-tag-and-developed-through-go-work.md:20-23`) and ADR-0053 (`docs/adr/0053-projects-are-released-by-toleo.md:28-31`, `:105`) state the policy: the go command fetches a required version even in workspace mode, so a new sibling needs a hand-pushed `source/<p>/v0.0.0` tag on `main` before anything requires it. This supersedes ADR-0006's directory `replace` regime.

What the explorer additionally observed when `daemon` required `go.vipengele.org/httpserver v0.0.0` before the tag existed (since moved to `v0.2.0`, `source/daemon/go.mod:10`), not re-run by the curator:

- The failure is `unknown revision source/httpserver/v0.0.0`, from `go build ./...` in every dependent (`daemon`, `cli/core`, `cli/spec`, `update`), although `go.work` lists the sibling.
- Adding a `replace` of the sibling in `go.work` as a workaround is refused (`workspace module ... is replaced at all versions`).
- The default module proxy caches the miss for a short while after the tag is pushed; `GOPROXY=direct GONOSUMDB=go.vipengele.org` resolves it at once.
