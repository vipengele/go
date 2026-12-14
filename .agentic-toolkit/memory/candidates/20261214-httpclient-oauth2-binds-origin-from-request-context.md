---
about: "The httpclient auth filter binds its origin from a per-request context value, never from the Attributes, because Attributes are shared across every Client sending on one context"
saw:
  - source/httpclient/request.go
  - source/httpclient/oauth2.go
  - source/httpclient/policyfilter.go
---

`WithAttributes` returns the caller's existing `*Attributes` unchanged, so two Clients sending on one
context (concurrently, or one inside the other's Filter) write the same map
(`source/httpclient/attributes.go`). The `BaseURL` attribute that `Request.send` records is therefore
informational only: another Client can overwrite it between the write and a Filter's read, and a
caller's `Attr` of the same name overrides it. `oauth2Auth.boundOrigin` (`source/httpclient/oauth2.go`)
reads the Client's base URL from `requestBaseURLKey{}`, a value `send` puts on the request's own
context (`source/httpclient/request.go`), so an unbound filter can never bind to another Client's
origin and send its bearer token there. An origin a caller wants other than the Client's base URL is
set with `WithOAuth2BoundOrigin`.

The regression tests are `TestOAuth2DoesNotBindToTheBaseURLOfAClientSendingInsideTheChain` and
`TestOAuth2DoesNotBindToTheBaseURLOfAClientSendingConcurrentlyOnASharedContext`
(`source/httpclient/oauth2_test.go`).
