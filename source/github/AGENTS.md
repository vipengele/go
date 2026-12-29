# github

`go.vipengele.org/github`: a client for GitHub's REST and GraphQL APIs, which also reads the latest release
tag from a web redirect and downloads files, built on `httpclient`. ADR-0101 holds its
rules (two client types, the wait a rate limit decides, what a write is sent again after) and
ADR-0085 the token and ETag rules. Read `doc.go` first. It requires `commons`, `resilience` and
`httpclient`, each required at a tag and developed through the root `go.work` (ADR-0053).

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
- A list endpoint goes through `rest.List`, or `rest.ListWrapped` for an object with `total_count`,
  never a loop of its own: every page is read or the call fails. `rest.Pages` yields a page at a
  time to a caller that may stop early.
- `ListWrapped` fails when fewer items can be read than `total_count` says, as may happen where
  GitHub caps results (filtered workflow runs).
- Releases are read from the API (`releases.go`). `LatestReleaseTag` reads a web page through
  `rest.Client.Page`: no credential, cookie jar, followed redirect, cache or retry, and any answer but a
  redirect to a release tag page is an `*UnexpectedRedirectError`.
- `Download` sends through `rest.Client.Download`, a client of its own with no credential, cache or
  cookie jar. It logs nothing and its errors name no query, fragment or userinfo of a URL, since the
  signed URL GitHub redirects to holds a credential. A change to it keeps both.
- A GraphQL query goes through `Query` or `QueryPages`, never a hand-written document, and no
  mutation is exported.
- A new method is listed in `TestOnlyAClientHasTheWrites` as a read or a write.
- A request that sets `HandlesNotModified` or `If-None-Match` bypasses the cache.
- `depguard` in `.golangci.yml` allows the standard library and the packages it names, each ending in
  `$`: an entry without it matches by prefix, so `go.vipengele.org/github` would admit
  `go.vipengele.org/github/app`. A new package, of this module or a sibling, needs its own entry.
  A second rule denies `github/app` to every file outside `source/github/app`.
- `.toleo.yaml` excludes the project from releases, so no tag is cut for it.
