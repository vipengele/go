---
name: encoded-response-embeds-an-unversioned-message
kind: gotcha
description: EncodeResponse embeds the unexported wireMessage without its own version, so building it from EncodeMessage output nests a second v:1 and changes the stored form.
anchors:
  - path: source/ai/conversational/core/codec.go
    blob: d512087e66ad
confidence: verified
---

`EncodeMessage` writes a versioned envelope, `wireMessageEnvelope`
(`source/ai/conversational/core/codec.go:36-39`, `:88-94`). `EncodeResponse` puts the bare `wireMessage`
under `message`, with one `v` at the top (`:41-46`, `:112-118`), and `DecodeResponse` checks only that
top one (`:127`).

This matters when the **Message** encoding moves to `ai/core` while the response stays in
`conversational/core` (`docs/adr/0062-what-every-ai-seam-shares-lives-in-ai-core.md:16-20`): the obvious
replacement, calling the exported `EncodeMessage` across the package boundary, silently writes
`{"v":1,"message":{"v":1,...}}`. The shared package has to expose the unversioned form as well.
