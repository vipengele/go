---
about: "httpclient.WithAttributes returns a context that already carries an Attributes unchanged, so the ai/anthropic doer hides the caller's set before marking Idempotent, and the request's filters then neither see nor write back the caller's attributes"
saw:
  - source/ai/anthropic/doer.go
  - source/httpclient/attributes.go
---

`httpclient.WithAttributes` shares one `*Attributes` across every layer: a context that carries a set
is returned as it is (`source/httpclient/attributes.go`). The `ai/anthropic` doer marks each SDK
request `Idempotent` so the client's retry filter may repeat a POST; written into the caller's shared
set, the mark would stay on it and make every later request sent with that context idempotent. The
doer therefore wraps the request context in `withoutAttributes`, whose `Value` returns nil for an
`*httpclient.Attributes`, so `WithAttributes` allocates a set of the request's own
(`source/ai/anthropic/doer.go`, `doer.Do`, `withoutAttributes`;
`TestDoerLeavesTheCallersAttributesUnmarked`).

The cost: `Attributes` has no copy or enumerate, so the request starts empty. A caller cannot read
`httpclient.Attempts` or the circuit state back from its own set, and filters never see attributes the
caller put there. Lifting it needs a per-request derive helper in `source/httpclient`.
