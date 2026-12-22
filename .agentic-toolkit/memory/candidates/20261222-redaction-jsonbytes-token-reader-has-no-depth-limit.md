---
about: "Redactor.JSONBytes reads tokens with json.Decoder.Token, which has no nesting limit, so the rewriter counts depth itself; the content driver is JSONBytes because Redactor.JSON(string) is the log-line method"
saw:
  - source/commons/redaction/json.go
  - source/commons/redaction/redactor.go
---

`json.Decoder.Token` pushes `[` and `{` without the 10000-level check that `Decode`, `Unmarshal` and
`Valid` apply, and `jsonRewriter.value` recurses once per level, so a body of opening brackets would
exhaust the stack, which `recover` cannot catch. `jsonRewriter.enter` counts depth against
`maxJSONDepth` and refuses with `ErrCannotRedact` (`source/commons/redaction/json.go`,
`TestJSONBytesBoundsNesting`). A claimed subtree goes through `Decode`, which has its own limit.

A string token is redacted on its decoded text (`quoteJSON(decoded)` through `Redactor.JSON`), not on
its raw escaped bytes: prefix rules match literal text only, so `\u0067hp_` or `\/` inside a secret hid
it (`TestJSONBytesRewritesOnlyClaimedValues`).

The bytes driver is `Redactor.JSONBytes` because `Redactor.JSON(string) string`, the log-line
method that `commons/logging` and several tests call, already holds the name
(`source/commons/redaction/redactor.go`).
