# httpserver

`go.vipengele.org/httpserver`: the HTTP server kit. `New` wraps a handler in a fixed chain of
hardening middleware (recover, log, secure headers, host and origin allow-lists, authentication,
body limit), sets conservative timeouts and limits, and returns the `*http.Server` for the caller to
serve (ADR-0026, ADR-0049). Read `doc.go` first. It requires `go.vipengele.org/commons` for the
error envelope and nothing beyond the standard library.

## Commands (run from `source/httpserver`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library, `go.vipengele.org/commons/envelope`
  and this module, nothing else, and `gochecknoglobals` is on: defaults are built by functions,
  never package variables.
- The middleware order in `New` is fixed and each position has a reason (`doc.go`); a change to it
  is a change to what every rejected request looks like.
- `go.mod` carries a directory `replace` of `commons` while the two are developed together
  (ADR-0006); it is dropped on the release commit.
