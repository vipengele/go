# A Host runs hosted services and tasks, and a daemon is a group of them

Status: accepted. It supersedes the Runner contract and the Supervisor of
`0021-a-runner-starts-when-ready-and-reports-its-exit-through-done.md` and
`0071-the-supervisor-stops-runners-in-reverse-order-within-one-grace-period.md`, whose start-when-ready
contract, reverse stop order and single grace period carry over to `host`. It amends
`0018-logging-is-an-opt-in-app-option.md`: under a Host, logging is configured by a Host step and may
be set from configuration as well as from flags. It amends
`0049-httpserver-is-a-project-of-its-own-and-owns-the-serve-lifecycle-and-health.md`:
`httpserver` also requires `host`, and the Runner that wraps it becomes a Service of `httpserver`.
`0099-a-service-reports-its-status-and-an-update-is-confirmed-once-every-member-runs.md`
amends it: a service reports whether it runs or waits, and one that waits counts as started.

`source/host` implements the rules on the Host itself: the kinds of work, the engine, the run call,
the build steps and the process-wide state. The rules on its users are partly in the code:
`httpserver` attaches a server to a Host, and a daemon is a Group of members on one, to which
`daemon` adds the instance lock, the update guard, health, reload, systemd and the Windows service as
companions. The rest is decided and not in the code: `cli/core` does not depend on `host`, and a
command line runs under no Host.

A server, daemons and commands in one program need one configuration, one logger, one root context,
one stop order and one grace period. A Supervisor per daemon gives each its own, and a server built
beside it gets none.

## The rule

- **A project.** `host`, on which `httpserver`, `daemon` and `cli/core` depend; it depends on none of
  them. It requires `commons` and `config`.
- **Two kinds of work.** A `Service` runs until told to stop, and stopping by itself is a failure. A
  `Task` is a `Service` marked as one that completes, and finishing cleanly is expected. A
  `Companion` is a service that supports the others (signals, service manager, instance lock) and
  never keeps the Host running.
- **One engine.** A `Group` starts its members in order, stops them in reverse and is itself a
  service or a task. A daemon is a Group. There is no Runner or Supervisor, and one grace period
  covers the whole tree.
- **One run call.** `Host.Run` runs everything. What the process needs from the operating system is
  added as companions, not run by a second call.
- **Fixed build steps.** Configuration, then logging, which can read it, then services. The Host
  knows no flag, key or file of its own; `config` loads what the steps name. A logger given to
  `host.New` is used until the logging step replaces it.
- **Commands keep their handlers.** A command line is a Task; a handler that serves adds services to
  the Host, which starts them when the handler returns.
- **Process-wide state.** A default Host sets `slog`'s default logger and starts the root Execution
  context. There is no process-wide configuration: it is read from the Host that was passed.

## Considered options

- **A Host on top of an unchanged Supervisor.** Two things that run things, two interfaces, two stop
  orders and two grace periods.
- **A daemon host type, or a second `daemon.Run`.** Two entry points for one process.
- **One interface and a lenient or strict setting.** The same worker behaves differently by where it
  is put, and one group cannot hold a migration and a poller.
- **A command as a set of services it starts.** It replaces command handlers with declarations.
- **The Host reading `--log-level` itself.** The command line belongs to `cli/core`.
- **A process-wide configuration.** An untyped global whose dependence no signature shows.
- **The logging or configuration step supplying a ready value to a Host that depends on neither.**
  Every service writes the same load-and-unwrap code.

## Consequences

- Breaking at `v0` for `daemon` and its adapters.
- Every user of a Host takes `config` and its YAML library.
- TypeScript uses the same names for hosted services; it has no daemons.
