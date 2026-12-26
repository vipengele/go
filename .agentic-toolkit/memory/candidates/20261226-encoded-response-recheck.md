---
about: "EncodeResponse embeds ai.EncodeMessageBody, the unversioned message, as a json.RawMessage in an envelope encoded with SetEscapeHTML(false); ai.EncodeMessage there would nest a second v"
saw:
  - source/ai/conversational/core/codec.go
  - source/ai/conversational/core/codec_test.go
  - source/ai/core/codec.go
targets: encoded-response-embeds-an-unversioned-message
verdict: now-false
---

The trap holds, the mechanism the note names does not: `wireMessage` is private to `source/ai/core/codec.go`,
which exports the unversioned form as `EncodeMessageBody` and `DecodeMessageBody`.
`source/ai/conversational/core/codec.go` owns a `codecVersion` of its own for the envelope, and
`TestEncodedResponseBytes` in `codec_test.go` pins the stored bytes. An envelope encoder that escapes HTML
rewrites `<`, `>` and `&` inside the embedded message.
