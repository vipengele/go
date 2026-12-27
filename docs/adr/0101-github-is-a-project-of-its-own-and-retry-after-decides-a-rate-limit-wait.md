# `github` is a project of its own, and `Retry-After` decides a rate-limit wait

Status: accepted. It keeps the rules of ADR-0085
(`0085-github-api-requests-carry-a-token-kept-to-the-api-host-and-revalidate-with-etags.md`) for the
token and for ETags, and tightens the first from the host to the origin.

`source/github` is one client for GitHub's API, built on `httpclient`, for this repository's `update`
and for tools in other repositories that each carry a request helper, an error type, a rate-limit
parser and a pagination loop. Those copies disagree, so a tool behaves differently on the same
answer from GitHub. It is a project and not a package of `httpclient` because its consumers, its
reasons to change and its release cadence are GitHub's, not HTTP's (the test of ADR-0048).

## The rules

- **`Retry-After` decides the wait.** A 403 or 429 is a rate limit when it carries `Retry-After`, or
  `X-RateLimit-Remaining: 0`, or a message naming a secondary rate limit, and every 429 is one. The
  wait is `Retry-After` when present, else the time to `X-RateLimit-Reset` when nothing remains, else
  one minute, doubled for each further rate limit of the call. That is the order GitHub documents. A
  time GitHub names is measured against the `Date` of its answer. A GraphQL answer of 200 that reports
  a rate limit in its `errors` follows the same rule.
- **A call waits up to one minute by default, all its waits together.** When the next wait would pass
  that, the call returns the typed error at once, with the time to come back. The caller moves the
  ceiling or turns waiting off.
- **A write is sent again only after a rate limit,** which GitHub answers without doing the work. A
  write that met a 5xx or a lost connection may have happened, and is reported.
- **The retry loop is `httpclient`'s.** Its retry Filter takes a caller's classification of an answer,
  and `github` supplies GitHub's.
- **Two client types.** `ReadClient` is built from a token and has no method that writes. `Client`
  has the writes and is built, by name, from a token or an App installation. A token can therefore
  write, but only where the code asked for the type that does.
- **App authentication is the package `github/app`.** `github` never imports it, so a tool can prove
  by its import graph that a package cannot reach the private key.
- **A GraphQL query is exported, a mutation is not.** The caller supplies everything after the
  operation's name; the library writes the `query` keyword and names that operation in the request, so
  GitHub runs that one and a mutation in the text is never run.
- **Neither the token nor the API URL comes from the environment.** Which apply is the tool's precedence.
  The proxy does, as for any `httpclient`, unless the caller's own client sets a Transport.

## Considered options

- **`X-RateLimit-Reset` first,** as `update` does. Rejected: with both present it waits for the hourly
  quota where GitHub asked for seconds.
- **The later of the two.** Never sends a call bound to be refused, but follows no documented order,
  and a call refused for the spent quota is itself answered with the time to wait.
- **A token that can never write.** Rejected: tools post comments, reviews and statuses with the token
  of their CI job, and would keep a second client for it.
- **A rate-limit Filter in `github`.** Rejected: a second retry loop beside `httpclient`'s, which
  ADR-0093 exists to avoid.
- **App authentication in the package `github`.** Rejected: the read client could still not be built
  from an App, but an import check sees packages, not types.

## Consequences

- `update` reports the `Retry-After` time when both headers are present once it moves onto `github`.
- A repository's own guard against write endpoints in its source does not see the ones in `github`;
  the type a package is handed is what guards it.
- `source/github/go.mod` requires `commons`, `resilience` and `httpclient`; `httpclient` knows nothing
  of GitHub.
