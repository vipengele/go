# github

`go.vipengele.org/github`: a client for GitHub's REST and GraphQL APIs, which also reads the latest release
tag from a web redirect and downloads files, built on `httpclient`. ADR-0101 holds its
rules (two client types, the wait a rate limit decides, what a write is sent again after) and
ADR-0085 the token and ETag rules. Read `doc.go` first. It requires `commons`, `resilience` and
`httpclient`, each required at a tag and developed through the root `go.work` (ADR-0053).
The package `app` holds GitHub App authentication and imports `github` and `internal/rest`.

## Commands (run from `source/github`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
```

## Gotchas

- `ReadClient` and `Client` share methods by embedding: a method that reads goes on `reads` and sends
  through `rest.Client.Read`, one that writes goes on `writes` and sends through `rest.Client.Write`.
  The choice is by effect, not HTTP method, and decides what is sent again after a failure.
- A REST read goes through the helpers of `get.go`: `get` for one object, `list` for an array,
  `listWrapped` for an object with `total_count`, and `rest.ListWrappedWith` when the object also holds
  a string about the whole list. A list never has a loop of its own: every page is read or the call fails.
  `rest.Pages` yields a page at a time to a caller that may stop early.
- A GraphQL connection is read through `connection.page`, which refuses a null page or node, and a
  GraphQL author through `graphQLActor.actor`, which spells a bot as REST does.
- A list GitHub ends at a cap goes through `rest.ListCapped` or `rest.ListWrappedCapped`, which fail it
  with the cap as `Limit`. No endpoint checks a cap itself.
- Releases are read from the API (`releases.go`). `LatestReleaseTag` reads a web page through
  `rest.Client.Page`: no credential, cookie jar, followed redirect, cache or retry, and any answer but a
  redirect to a release tag page is an `*UnexpectedRedirectError`.
- `Download` sends through `rest.Client.Download`, a client of its own with no credential, cache or
  cookie jar. It logs nothing and its errors name no query, fragment or userinfo of a URL, since the
  signed URL GitHub redirects to holds a credential. A change to it keeps both.
- A GraphQL query goes through `Query` or `QueryPages`, never a hand-written document, and no
  mutation is exported.
- A new method is listed in `TestOnlyAClientHasTheWrites` as a read or a write, and a write also in
  the table of `TestAWriteIsSentAgainOnlyAfterARateLimit`.
- A string the caller gives as one path segment of a write (a label name, a SHA, a workflow) goes
  through `pathSegment`, which escapes it and refuses an empty one; `httpclient` refuses a dot segment.
- A request that sets `HandlesNotModified` or `If-None-Match` bypasses the cache. A read that sends
  its own `Accept` must, since the cache keys an entry by URL alone.
- A list ends on a page whose `Link` names no next one, whatever its size. Such a page is never cached:
  a 304 to it would end a list that has grown. Nor is the page at `MaxPages`: the next relation restored to
  a 304 would fail a list that has shrunk to fit.
- `depguard` in `.golangci.yml` allows the standard library and the packages it names, each ending in
  `$`: an entry without it matches by prefix, so `go.vipengele.org/github` would admit
  `go.vipengele.org/github/app`. A new package, of this module or a sibling, needs its own entry.
  A second rule denies `github/app` to every file outside `source/github/app`, and `deps_test.go`
  fails when `github` depends on it.
- The Installation's OAuth2 Filter is outside the retry Filter: all attempts of a call carry one token,
  and an error of the token exchange is not retried by the call. The `rest.Bearer` Filter is inside it:
  each attempt asks for the secret, so an App's JWT is signed after a rate-limit wait, not before.
- The client that exchanges for an installation token never waits on a rate limit and never carries the
  Installation's Filter, which would wait on itself.
- The exchange a request starts runs on the context values of that request, except the
  `httpclient.Attributes`: `httpclient.OAuth2` gives the exchange a set of its own, which its two
  requests share.
- `Installation.Token` starts an exchange too, outside `httpclient.OAuth2`: one per call, on the caller's
  context, ended after two minutes at most. It waits on no rate limit. Its token is not the one the Filter
  holds and nothing renews it, and its error is not kept.
- A request in the last five minutes of the token held is sent with it at once, and the exchange runs
  beside it and can outlive it. A request waits, up to the two minutes an exchange has, only when no
  token is held or the one held has expired or met a 401. A test that sends in those minutes runs in a
  `synctest` bubble on `inMemory` and calls `synctest.Wait` before it counts exchanges.
- `app`'s token source keeps the error of an exchange of its own that fails in those five minutes, until the rate
  limit ends or for 30 seconds, never past the token's expiry: `httpclient.OAuth2` keeps none, and would
  exchange again beside every call, with no caller seeing the error. A 401 in that time starts no
  exchange and fails the call with the kept error. No other error is kept.
