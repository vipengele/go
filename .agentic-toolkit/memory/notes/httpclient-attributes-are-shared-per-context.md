---
name: httpclient-attributes-are-shared-per-context
kind: gotcha
description: httpclient.WithAttributes returns a context that already carries an Attributes unchanged, so every Client and layer on one context writes one shared set; per-request state must live elsewhere.
anchors:
  - path: source/httpclient/attributes.go
    blob: 186f620c85fa
  - path: source/httpclient/request.go
    blob: f0a8254aa16e
  - path: source/httpclient/oauth2.go
    blob: 1f3e319b8d62
  - path: source/ai/anthropic/doer.go
    blob: bb957cbc19c5
confidence: verified
---

`WithAttributes` returns ctx as it is when it already carries a set (`source/httpclient/attributes.go:105-111`), so two Clients sending on one context — concurrently, or one inside another's Filter — write the same `*Attributes`. Two consequences already paid for:

- **Auth origin binding.** The `BaseURL` attribute `Request.send` records is informational only: another Client can overwrite it between the write and a Filter's read, and a caller's `Attr` of the same name overrides it (`source/httpclient/request.go:226-240`). `oauth2Auth.boundOrigin` (`source/httpclient/oauth2.go:383-391`) therefore reads the Client's base URL from `requestBaseURLKey{}`, a value on the request's own context (`request.go:285`, `client.go:189`), so an unbound filter never binds to another Client's origin and sends its bearer token there. Pinned by `TestOAuth2DoesNotBindToTheBaseURLOfAClientSendingInsideTheChain` and `...SendingConcurrentlyOnASharedContext` (`oauth2_test.go:1320`, `:1370`).
- **ai/anthropic Idempotent mark.** The doer marks each SDK request `Idempotent`; written into the caller's set it would make every later request on that context idempotent. `doer.Do` wraps the context in `withoutAttributes`, whose `Value` hides the `*httpclient.Attributes` (`source/ai/anthropic/doer.go:38-40`, `:104-117`), so the request gets a fresh set. Cost: `Attributes` has no copy or enumerate, so the request starts empty — the caller cannot read `httpclient.Attempts` or circuit state back, and filters never see the caller's attributes. Lifting that needs a per-request derive helper in `source/httpclient`.
