# github

`go.vipengele.org/github`: a client for GitHub's REST and GraphQL APIs, built on `httpclient`. ADR-0101 holds its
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
- A REST read goes through the helpers of `get.go`: `get` for one object, `list` for an array,
  `listWrapped` for an object with `total_count`, and `rest.ListWrappedWith` when the object also holds
  a string about the whole list. A list never has a loop of its own: every page is read or the call fails.
- A GraphQL connection is read through `connection.page`, which refuses a null page or node, and a
  GraphQL author through `graphQLActor.actor`, which spells a bot as REST does.
- A list GitHub ends at a cap goes through `rest.ListCapped` or `rest.ListWrappedCapped`, which fail it
  with the cap as `Limit`. No endpoint checks a cap itself.
- A GraphQL query goes through `Query` or `QueryPages`, never a hand-written document, and no
  mutation is exported.
- A new method is listed in `TestOnlyAClientHasTheWrites` as a read or a write.
- A request that sets `HandlesNotModified` or `If-None-Match` bypasses the cache. A read that sends
  its own `Accept` must, since the cache keys an entry by URL alone.
- A list ends on a page whose `Link` names no next one, whatever its size. Such a page is never cached:
  a 304 to it would end a list that has grown. Nor is the page at `MaxPages`: the next relation restored to
  a 304 would fail a list that has shrunk to fit.
- `depguard` in `.golangci.yml` allows the standard library and the packages it names, each ending in
  `$`: an entry without it matches by prefix, so `go.vipengele.org/github` would admit
  `go.vipengele.org/github/app`. A new package, of this module or a sibling, needs its own entry.
  A second rule denies `github/app` to every file outside `source/github/app`.
- `.toleo.yaml` excludes the project from releases, so no tag is cut for it.
