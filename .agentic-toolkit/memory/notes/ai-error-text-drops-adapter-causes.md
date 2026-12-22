---
name: ai-error-text-drops-adapter-causes
kind: gotcha
description: conversational.Error prints its cause only when it is the unexported invalidError, so the positions the anthropic adapter's invalid() builds never appear in Error() and are reachable only through Err.
anchors:
  - path: source/ai/conversational/core/error.go
    blob: 54604582fdf6
  - path: source/ai/anthropic/request.go
    blob: 171eca6c2138
confidence: verified
---

`(*Error).Error` adds cause text only when `errors.As` finds the unexported `invalidError`
(`source/ai/conversational/core/error.go:48-53`, type at `:68`). This is deliberate: an SDK cause may
quote the prompt or the response (`error.go:36-37`).

The side effect is that the anthropic adapter's `invalid()` wraps a plain `fmt.Errorf`
(`source/ai/anthropic/request.go:205-207`), so "message 2 content 1: ..." is absent from the printed
error although it holds no content. Read it from `Err`.

ADR-0062 (`docs/adr/0062-what-every-ai-seam-shares-lives-in-ai-core.md:37-38`) plans an exported
printed-cause error in `ai/core`. Once adapters can use it, any text they put there is printed and must
carry no prompt or response text.
