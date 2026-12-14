---
about: "A sibling required at a version with no tag fails every go command in workspace mode, even when go.work lists the sibling, so a new project another one requires needs a hand-pushed v0.0.0 tag on main first"
saw:
  - source/daemon/go.mod
  - docs/adr/0053-projects-are-released-by-toleo.md
  - .agentic-toolkit/definitions/rules/a-sibling-is-required-at-a-tag-and-developed-through-go-work.md
---

`source/daemon/go.mod` requires `go.vipengele.org/httpserver v0.0.0`. With no `source/httpserver/v0.0.0`
tag and no `replace`, `go build ./...` in `daemon`, `cli/core`, `cli/spec` and `update` fails with
`unknown revision source/httpserver/v0.0.0`, although `go.work` lists `./source/httpserver`. Any
untagged version fails the same way. A `replace` of the sibling in `go.work` is refused (`workspace
module ... is replaced at all versions`). The `v0.0.0` tag on `main` makes the version resolvable
and the workspace then supplies the code (ADR-0053, "No `replace` between siblings").

The default module proxy caches the miss for a short while after the tag is pushed;
`GOPROXY=direct GONOSUMDB=go.vipengele.org` resolves it at once.
