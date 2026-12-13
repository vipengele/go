# A daemon's status URL carries no secret, and its client's policy is the consumer's

Status: accepted. It decides what `go.vipengele.org/daemon/daemoncmd`'s `status` and
`update-status` commands do with the URL and the answer of a daemon's health endpoint
(`docs/adr/0025-health-is-checked-on-demand-with-distinct-liveness-and-readiness.md`). The
authentication of that endpoint
(`docs/adr/0026-the-http-server-kit-has-a-fixed-middleware-order-and-pluggable-auth.md`) stands.

The commands request `<base>/status`, where the **Resolver** an embedding application supplies
returns the base URL. A URL that holds a password or a token puts it in the command's error text,
in the `Referer` of a redirect and in a peer's reason phrase. Each of those has a patch, and each
patch leaves the next place open.

## The rule

- **A secret does not travel in a URL.** A request that reaches `/status` has passed proxies, load
  balancers, client and server access logs and the tools that run the command, and none of them is
  this library. Hiding a URL in the command's own error text protects one of many places and
  promises what nobody can keep. A credential goes in a request header, which is what the daemon's
  `Authenticator` reads (ADR-0026): `Authorization: Bearer <token>`.
- **The Resolver returns an address, not a credential.** The commands write the URL they were given,
  and the text `net/http` returns for a failed request, into their errors as they are: the
  operator needs the address that failed.
- **Redirects follow the client.** The commands use the `http.Client` they were given
  (`WithHTTPClient`), `http.DefaultClient` by default, and take its redirect policy as it is. A
  header that a `RoundTripper` adds is sent on every hop, a redirect to another host included, so
  a consumer that sends a credential supplies a client whose `CheckRedirect` refuses redirects.
- **Answer text is shown as it comes.** A non-200 answer is reported as its status line, and a
  snapshot's error fields are printed as the daemon wrote them. With the default client the host
  that answers can be one a redirect names, not only the endpoint the application configured, and
  a terminal interprets what it is shown. A consumer that cannot trust the endpoint refuses
  redirects and runs the command where its output is not a terminal.

## Considered options

- **Redact the URL in every error.** Rejected. The URL appears in the parse error, the transport
  error, the redirect `Location`, the `Referer` and the reason phrase of a peer that echoes it, so a
  fix for one place leaves the others, and a partial redaction reads as a guarantee.
- **Refuse redirects in the command.** Rejected. Redirect policy belongs to the `http.Client` the
  consumer supplies, which may already follow a fixed set of hops; a command that overrides it
  surprises that consumer.
- **Filter the peer's reason phrase and error text.** Rejected. A filter is a second place to be
  wrong, and the consumer who needs one controls the client and the terminal.

## Consequences

- The documentation of `Resolver` states the first two rules.
- A daemon whose endpoint needs a header is reached through `WithHTTPClient` with a `RoundTripper`
  and a `CheckRedirect` that refuses redirects.
