# A daemon's status URL carries no secret, and its client's policy is the consumer's

Status: accepted. It decides what `go.vipengele.org/daemon/daemoncmd`'s `status` and
`update-status` commands do with the URL and the answer of a daemon's health endpoint
(`docs/adr/0025-health-is-checked-on-demand-with-distinct-liveness-and-readiness.md`). The
authentication of that endpoint
(`docs/adr/0026-the-http-server-kit-has-a-fixed-middleware-order-and-pluggable-auth.md`) stands.

The commands request `<base>/status`, where the **Resolver** an embedding application supplies
returns the base URL. A URL that holds a password or a token invites one family of cases: the
command's error text, a redirect or a peer's reason phrase carries it somewhere an operator did
not intend. Each case has a patch, and each patch opens the next case.

## The rule

- **A secret does not travel in a URL.** A request that reaches `/status` has passed proxies, load
  balancers, client and server access logs and the tools that run the command, and none of them is
  this library. Hiding a URL in the command's own error text protects one of many places and
  promises something nobody can keep. A credential goes in a header, which is what the daemon's
  `Authenticator` reads (ADR-0026): `Authorization: Bearer <token>`.
- **The Resolver returns an address, not a credential.** Its documentation says so. The commands
  write the URL they were given, and the text `net/http` returns for a failed request, into their
  errors as they are, because that is what a client does and what an operator needs to find the
  endpoint that failed.
- **Redirects follow the client.** The commands use the `http.Client` they were given
  (`WithHTTPClient`), `http.DefaultClient` by default, and take its redirect policy as it is. A
  consumer that wants none passes a client with a `CheckRedirect` that refuses.
- **Peer text is not filtered.** The reason phrase and the body of an error answer reach the
  operator who ran the command against an endpoint the application configured.

## Considered options

- **Redact the URL in every error.** Rejected. The URL appears in the parse error, the transport
  error, the redirect `Location`, the `Referer` and the reason phrase of a peer that echoes it, and
  a fix for one place leaves the others. A partial redaction reads as a guarantee, which is worse
  than none.
- **Refuse redirects in the command.** Rejected. Redirect policy belongs to the `http.Client` the
  consumer supplies, which may be a client that already follows a fixed set of hops; a command that
  overrides it surprises that consumer.
- **Filter the peer's reason phrase and error text.** Rejected. The text is shown to the operator
  who configured the endpoint, and any filter is a second place to be wrong.

## Consequences

- The `Resolver`, `NewStatus` and `NewUpdateStatus` documentation states the first two rules
  (vipengele/go#378).
- A daemon whose endpoint needs a header is reached through `WithHTTPClient` with a `RoundTripper`;
  a direct `WithHeader` option makes a header as easy as a query parameter (vipengele/go#380).
- A finding that a URL secret leaks through one of these paths is answered by this decision, not by
  a patch.
