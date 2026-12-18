# An execution context travels in every context, and only its ID crosses services

Status: accepted. It amends the Request ID clause of
`0049-httpserver-is-a-project-of-its-own-and-owns-the-serve-lifecycle-and-health.md`, whose header
contract stands but whose storage moves, and it amends the logger of
`0051-libraries-take-only-a-redacting-logger-from-commons-logging.md`, which keeps its Redacting
logger but loses the methods that take no context. It applies the placement of
`0040-the-shared-clock-lives-in-commons.md`: a standard-library-only type that every project may use
lives in `commons`.

A service handling a request, a command or a daemon's start runs under values that belong to that
work: the Request ID, and whatever an application adds as it learns more, such as the tenant a
request serves. They have to be readable anywhere in the call tree, written into every log record,
and joinable with the records of the services the work calls. Today only `httpserver` keeps a
Request ID, `httpclient` sends nothing, and no log handler reads a `context.Context`.

## The rule

- **A package of `commons`.** `commons/execctx`, standard library and `commons/clock` only. A
  project of its own would add a module and a version for a type with no dependency of its own.
  The package is not named `context`, which shadows the standard library at every call site.
- **A node in a hierarchy.** An **Execution context** is a node, as a span is. It fixes at creation
  its ID (32 hex digits from `crypto/rand`), its **Entry point** (function, file and line of the
  code that started it, from `runtime.Caller`), the time it started (from a `commons/clock` Clock,
  `clock.System()` unless `WithClock` gave the context another) and its parent. These never change.
- **Ambient because the context is always passed.** The node travels in the `context.Context`, and
  the platform's code takes a `context.Context` as the first parameter of every function and method
  that is not a plain accessor of its own fields, `main`, `init`, a test, a function literal, a
  function that already receives a value carrying a context (`*http.Request`) and a method whose name
  and signature match a method of an interface declared outside the module. An analyzer enforces it
  against a baseline of the functions that existed when it was introduced, so it binds new functions
  and the baseline shrinks as they are fixed; it runs in CI with a ban on `context.Background()` and
  `context.TODO()` outside `main`, tests and test-kit packages. A `go` statement in a function that
  holds a context references one. Code that is handed the context therefore reads the node without
  any other channel, and the log handler, `Get` and a filter in a data layer read the same one. Code
  the platform does not own gets a node only when it is handed one.
- **Starting and ending.** `Entry(ctx)` returns a context holding a child of the node `ctx` holds,
  and a root when `ctx` holds none. `Isolated(ctx)` returns one holding a root, keeping `ctx`'s
  cancellation and deadline. Each also returns a `done` that closes the node: it records the end
  time, and a later `Set` on the node is dropped. The caller's own `ctx` is still the previous node,
  so nothing is "put back". `Execute(ctx, fn)` and `ExecuteIsolated(ctx, fn)` start the node, run
  `fn` under it and close it. The entry points of `cli/core` and of the `daemon` run under
  `ExecuteIsolated`, so every process has a **Root context**. A goroutine, a worker or a job queue
  carries the node of its work by being handed the `ctx`, or one derived from it by `Entry`.
- **Typed properties.** `NewKey[T](name)` declares a **Context property**; a key is identified by
  its name and type, so a function that returns a key is as good as a variable that holds it.
  `Set` writes to the node `ctx` holds and a later `Set` replaces the value; `Get` reads from that
  node and walks up to the first node that holds the key. The lookup is live: a descendant sees a
  value an ancestor sets after the descendant started, and an ancestor never sees a descendant's
  value. Nodes are safe for concurrent use. A `ctx` that holds no node reads as absent, and a
  consumer that filters by a property fails closed on absent.
- **Every property is logged.** `commons/logging`'s `Logger` has only methods that take a context
  (`Log`, `LogAttrs`, `DebugContext`, `InfoContext`, `WarnContext`, `ErrorContext`). Its handler
  writes the chain into each record: the group `execution_context` with the node's `id`, the `chain`
  of IDs from the root to the node (a Remote parent's among them) and the `entry_point`, then each
  property flattened, nearest value winning, as an attribute named by its key. A property therefore
  never holds a secret or personal data; the Redacting logger redacts what it finds by its rules,
  and it is the backstop, not the licence. A logger that was given a group nests these attributes in
  it, as `slog` does for every attribute added to a record.
- **Only the ID and the service name cross.** `httpclient` sends, on every request it sends and to
  every authority, the ID of the node the request's context holds in the header `X-Correlation-Id`
  and the name of the service in `X-Service-Name`, and keeps them across a redirect: the point is that
  a third party, an external service included, logs them and lets us find its records of our work by
  that ID. A header the caller set is replaced, and a request whose context holds no node or no name
  carries no such header. The **Service name** is fixed at the root, by the `WithServiceName` option
  of the node that starts the process (`cli/core` passes the root command's name and the `daemon` its
  service name), read with `ServiceName(ctx)` from the nearest node that holds one, and valid when
  `ValidServiceName` accepts it: 1 to 64 characters, each an ASCII letter or digit, '.', '_' or '-'.
  `httpserver` starts the node of each request under a **Remote parent** that holds the received ID,
  when the value is well-formed by the rules of the Request ID, and ignores it otherwise, never
  rejecting the request. A valid `X-Service-Name` is stored as the property `upstream_service` of
  the request's node; an invalid or repeated one is ignored. The Remote parent is a child of the node
  in the server's base context, usually the process root, and the request's node is its child, so the
  chain of a request is root, Remote parent, request. No other property crosses: a value that must
  reach another service is a parameter of the call, where its contract and its trust are explicit.
- **The Request ID is a property.** `httpserver` keeps the header contract of ADR-0049 (`X-Request-Id`
  in, validated or generated, and out) and stores the ID as a property of the request's node, so
  the log handler writes it with the rest and `httpserver.RequestID(ctx)` reads it from there. The
  Request ID and the node's ID are two values: the first names one request, and the second names
  one node and is the one that crosses.
- **The context carries request-scoped data and not configuration.** What a node holds is what the
  work learns about itself, such as the tenant and the Request ID. A dependency or a setting is a
  parameter or a field, so the inputs of a function stay visible in its signature.
- **OpenTelemetry stays out.** Nothing here imports it. A telemetry adapter may copy the node's ID
  and properties onto a span, from the context, in a later change.

## Considered options

- **An ambient current node kept as a goroutine label** (`runtime/pprof` labels, read back through a
  linkname of `runtime/pprof.runtime_getProfLabel`), so that a function with no context finds the
  node. Rejected. A goroutine inherits the node that was current when it was created, so a pool
  worker started during one request reads that request's node while it serves another, and the log
  and a tenant filter would agree on the wrong value; the symbol is a runtime internal that a Go
  release may remove; and the rule above makes it unnecessary for the platform's own code.
- **`jtolio/gls`.** Rejected. It reads values from stack frames and inherits only through its own
  `gls.Go`, so a goroutine started by `go` loses the node; its last commit is from 2018.
- **`modern-go/gls`.** Rejected. It reads the runtime's private `g` layout in assembly, with no
  inheritance, and a repository whose maintenance is in question.
- **A goroutine id parsed from `runtime.Stack`, in a map.** Rejected. It depends on the traceback
  text, takes microseconds, inherits nothing and leaks an entry per goroutine.
- **A logger with the context-less methods kept, adding the chain when the record's context holds a
  node.** Rejected. A record written without a context would carry nothing, and nothing would say so
  until someone read a log.
- **A bound logger, holding a context for the context-less methods.** Rejected. A function that
  forgets its context would log the root of the process and not its request, with no error.
- **Propagating declared properties across services.** Rejected. A value that crosses needs a codec,
  a size bound and a trust decision per value, with the forged-value case: a caller of an exposed
  service would set another tenant's identity. The gain over a parameter of the call is small, and
  the cost lands on every server.
- **Keeping the ID from external services** (dropping the header across a redirect to another
  authority, and an opt-out on the client). Rejected. An external service that logs the ID is the
  help we want: its records are found by the ID, and the label reveals nothing a request does not
  already tell it.
- **One header, `X-Correlation-Id: <service>:<id>`.** Rejected. The join key becomes a parsed
  string, ':' is outside the ID's characters and a service name containing it is ambiguous, and a
  party searching its logs by the ID matches a substring.
- **Reusing `X-Request-Id` for the node ID.** Rejected. The server's node would share its caller's
  ID, and an ID would no longer name one node.
- **A process-wide registry of properties.** Rejected for the reasons ADR-0052 rejects globals:
  tests could not run in parallel and two servers in one process would share keys.
- **A flat map in the context, with no hierarchy.** Rejected. A value set for one unit of work would
  have to be removed by hand at its end, and no record could say which work began it.
- **Snapshot children, copying the parent's values when they start.** Rejected. A property set late
  in the parent, such as a tenant learned after authentication, would not reach work the parent
  already started.
- **A package named `context`.** Rejected: it shadows the standard library.

## Consequences

- `cli/core`, `daemon`, `httpserver`, `httpclient`, `resilience` and `commons/logging` change;
  `commons` gains a package, which `bump_on: all` releases every dependent for.
- Removing the context-less methods of `Logger` is a breaking change at `v0` for every project that
  logs, and each function that logs must be handed a context.
- The rule is enforced by an analyzer, and an exemption comment bypasses it, so it is a convention
  that CI checks and not a compile error. Functions that existed before the analyzer sit in a
  per-project baseline until a retrofit removes them; `contextcheck` and `sloglint`, which would flag
  that code, are enabled with the retrofit.
- A goroutine that is started without the context carries no node; the analyzer flags a `go`
  statement in a function that holds a context and references none.
- A record written outside the request's node, such as the build-time warning of `httpserver` or
  one written before its first middleware, carries the node of its own `ctx` and nothing more.
- A record written through a plain `*slog.Logger` instead of the Redacting logger carries the chain
  only when its handler is the one of `commons/logging`.
- The headers go to every service the client calls, an external one included, and across every
  redirect. A name and a node ID are labels and carry no secret, so a third party that logs them
  learns which service called and which node, and nothing else.
- A consumer that needs a value in a called service passes it in the call. The Wekea Host's
  cross-process contract (wekea-ke/wekea#18) can rely on the node ID joining the records of caller
  and callee, and on nothing else of the context arriving.
