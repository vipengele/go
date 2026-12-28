# host

`go.vipengele.org/host`: the lifecycle engine that runs a program's services, tasks, companions and
groups with one stop order and one grace period. Read `doc.go` first, then
`docs/adr/0065-a-host-runs-hosted-services-and-tasks-and-a-daemon-is-a-group-of-them.md` at the repo
root. It depends on nothing but `commons` and `config` (`depguard` in `.golangci.yml`): it never imports
`httpserver`, `daemon` or `cli/core`, since the dependency runs from them to it (ADR-0065).

## Where things are

- `host.go`: `Host`, and the methods of `tree` that decide what becomes of members added while it
  runs. `signals.go`: `UseSignals`.
- `configuration.go`, `logging.go`: the two steps `Run` calls first. `root.go`: what a default Host
  sets up for the process, and the Execution context members run under.
- `engine.go`: starts, watches and stops one level of members. A `Group` (`group.go`) has an engine
  and so does the `Host`; all of them share one `tree` (`observer.go`).
- `status.go`: `Status`, what a member reports and `Host.Status` (ADR-0099). `service.go`: `NewService`,
  whose `Start` returns at the first report.

## Rules the code rests on

- An engine is used by one goroutine at a time; only its `exits`, `quit` and `wake` channels are
  shared. What all the engines share is in `tree`, whose `mu` is never held while a member or an
  Observer is called.
- Running Tasks are counted at any depth, in `tree`. A Task whose exit stops everything is not
  counted out, which is what keeps a held batch from starting while its failure travels up.
- The reload and update `EventKind`s are given by the companions of `daemon`, through `Host.Observe`.
  Their text matches that of `daemon`'s own kinds, which it converts to them.
- `engine.launch` gives each member its reporter in the context of `Start` (`reportKey`), which reaches a
  Service of `NewService` through any type that wraps it. Every other change of a status is the engine's:
  `failed`, `completed` and `startReturned`. A final status never changes, and two are compared by state
  and reason, since `==` panics on an error of an uncomparable type.
- The context a Service of `NewService` gives its run holds neither its reporter nor the tree, so a
  Service or Group that run starts by itself neither reports as the member nor joins the Host.
- `EventStopping` carries the failure everything stops for, that of a Group whose `Done` closed before it
  included (`tree.stopFor`). `UseUpdateGuard` takes a boot attempt back only when there is none.
- An error is a stop request, or the cancellation a stop caused, only when every leaf of it is one
  (`isOnly` in `errors.go`); `errors.Is` would drop a failure joined with it.
- A member that returned `ErrStop` keeps its status until it is stopped, so what reads the statuses at
  `EventStopping` sees whether it was waiting.
- Stopping everything is ending `tree.live`, never cancelling it with a failure as the cause: every
  Group would report that failure again.
- Members run under a child of the static root (`execute`), never of the node `Run`'s context holds,
  so they share no operation's Correlation ID (ADR-0064). A Group opens one node in `Start`, puts it
  in every context it gives its engine and closes it in `Stop`.
- The package holds no process-wide state. A default Host sets `slog`'s default inside the root's
  initialiser, so a second one fails before it touches the first one's logger. When the user's
  initialiser fails, it restores that default and the `log` package's output and flags there too,
  before the root is given up.
- A `config.Load` error may quote a configuration value, a secret included, so the Host never logs its
  text: the record carries only the key and origin of a `*config.FieldError`, as `FieldErrorAttrs`
  gives them, which `daemon` uses for a rejected reload. `Run` returns the error with its text intact.
- `slog.SetDefault` points the `log` package at the logger, which only a `logging.New` logger with no
  downstream handler keeps. A handler under a `logging.Wrap` logger, or a downstream one, may itself
  write through `log` and deadlock, so `log` then keeps its output, behind `Logger.RedactingWriter`,
  which redacts without entering the handler.
- A test uses `Secondary()`, which `newHost` adds. One that runs a default Host goes through
  `newDefaultHost`, which resets the root and `slog`'s default, and is not parallel.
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
