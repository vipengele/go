# host

`go.vipengele.org/host`: the lifecycle engine that runs a program's services, tasks, companions and
groups with one stop order and one grace period. Read `doc.go` first, then
`docs/adr/0065-a-host-runs-hosted-services-and-tasks-and-a-daemon-is-a-group-of-them.md` at the repo
root. It depends on nothing but `commons` (`depguard` in `.golangci.yml`): `httpserver`, `daemon` and
`cli/core` are to depend on it (ADR-0065), never it on them.

## Where things are

- `host.go`: `Host`, and the methods of `tree` that decide what becomes of members added while it
  runs. `signals.go`: `UseSignals`.
- `engine.go`: starts, watches and stops one level of members. A `Group` (`group.go`) has an engine
  and so does the `Host`; all of them share one `tree` (`observer.go`).

## Rules the code rests on

- An engine is used by one goroutine at a time; only its `exits`, `quit` and `wake` channels are
  shared. What all the engines share is in `tree`, whose `mu` is never held while a member or an
  Observer is called.
- Running Tasks are counted at any depth, in `tree`. A Task whose exit stops everything is not
  counted out, which is what keeps a held batch from starting while its failure travels up.
- Stopping everything is ending `tree.live`, never cancelling it with a failure as the cause: every
  Group would report that failure again.
- Tests of the engine, `Group` and `Host` run in a `testing/synctest` bubble (`inBubble`) on a manual clock, with signals from
  `WithSignalSource`; they wait with `synctest.Wait`, never by sleeping.

## Commands (run from `source/host`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
```
