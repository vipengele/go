# host

`go.vipengele.org/host`: the lifecycle engine that runs a program's services, tasks, companions and
groups under one root context, one stop order and one grace period. Read `doc.go` first, then
`docs/adr/0065-a-host-runs-hosted-services-and-tasks-and-a-daemon-is-a-group-of-them.md` at the repo
root. `httpserver`, `daemon` and `cli/core` are the projects built on it, so it depends on none of
them.

## Commands (run from `source/host`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
```
