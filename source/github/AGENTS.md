# github

`go.vipengele.org/github`: a client for GitHub's REST API, built on `httpclient`. ADR-0101 holds its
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
- `depguard` in `.golangci.yml` allows the standard library and the packages it names, each ending in
  `$`: an entry without it matches by prefix, so `go.vipengele.org/github` would admit
  `go.vipengele.org/github/app`. A new package, of this module or a sibling, needs its own entry.
  A second rule denies `github/app` to every file outside `source/github/app`.
- `.toleo.yaml` excludes the project from releases, so no tag is cut for it.
