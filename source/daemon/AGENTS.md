# daemon

`go.vipengele.org/daemon`: runs the long-running work of a process as Runners under a Supervisor,
and guards it with an instance lock so one instance of a tool runs at a time. It also adds what a
daemon needs from the operating system to a `host.Host` of `go.vipengele.org/host`, as companions
(ADR-0065); see "The companions of a Host".
Read `doc.go` first, then, at the repo root,
`docs/adr/0021-a-runner-starts-when-ready-and-reports-its-exit-through-done.md` (the Runner
contract) and `docs/adr/0071-the-supervisor-stops-runners-in-reverse-order-within-one-grace-period.md`
(reverse stop order within one grace period).

## Commands (run from `source/daemon`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
golangci-lint run
```

## Structure

- `runner.go` — the `Runner` interface: `Name`, `Start` that returns once the Runner is ready,
  `Done` and `Err` that report its exit, and `Stop`; the optional `Order() int` method; the
  optional `HealthChecker` interface, whose `CheckHealth` becomes a Readiness check named after
  the Runner.
- `supervisor.go` — `New` validates the Runners (non-empty, no nil, unique non-blank names) and
  sorts them stably by Order. `Run` starts them in turn within the start timeout, waits until the
  run context is done or a Runner exits, then calls `Stop` once on every Runner whose `Start` was
  called, in reverse start order within one grace period, and waits for its `Done`. `guard`
  recovers panics into `*PanicError`; `launched` tracks one Runner whose `Start` was called and
  is touched only by Run's goroutine. `Run` executes under `execctx.ExecuteRoot`
  (`go.vipengele.org/commons/execctx`), so every Runner's `Start` context holds one execution
  context, a child of the static root with no Correlation ID, named by `WithServiceName` or else by
  the root; with no root started it is a child of the node the context `Run` is given holds
  (ADR-0064). The health feed is separate, mutex-guarded state Run
  publishes at each transition (`feed`, `runPhase`, `runnerPhase`); `New` registers
  `supervisor.live`, `supervisor.ready` and each `HealthChecker` in the `WithHealth` registry, a
  `*health.Health` of `go.vipengele.org/httpserver/health`, as `health.NamedCheck`s through one
  `AddAll` as its last step, all or none. With `WithInstanceLock`, `Run` takes the instance lock
  before the first `Start` and releases it in a `defer`, after the stop phase, on every return
  path. With
  `WithSystemd` the watchdog is a mutex-guarded `{stop, stopped}`: armed after `READY=1`, disarmed
  when the stop phase begins, and it pings only while `SnapshotOf(ctx, health.Liveness)` reports
  live.
- `instance.go` — `AcquireInstance`, the instance lock (`instance.lock`, through
  `go.vipengele.org/filelock`) in the tool's runtime directory from `cli/spec/paths`, and the
  best-effort holder record (`instance.holder`); `Instance` with `Path` and an idempotent
  `Release`.
- The health model — `Health`, `New`, `Check`, `Kind`, `Snapshot`, the update state, the
  `/livez`, `/readyz` and `/status` handler and the sentinels `ErrBlankCheckName`,
  `ErrDuplicateCheck`, `ErrNilCheck`, `ErrUnknownKind` and `ErrCheckTimeout` — is package `health`
  of `go.vipengele.org/httpserver`, required at its last tag and developed through the root `go.work`. The
  wire contract is
  `docs/adr/0025-health-is-checked-on-demand-with-distinct-liveness-and-readiness.md`, and the
  update state is reported outside the check model
  (`docs/adr/0036-daemon-update-status-is-reported-outside-the-check-model.md`).
- `func.go` — `Func`, the Runner adapter for a function run in its own goroutine, and `WithOrder`
  (`OrderOption`, shared with the HTTP Runner).
- `http.go` — `NewHTTPServer` and `NewHTTPServerListener`, the `*http.Server` Runner, with
  `WithHTTPName` and `DefaultHTTPOrder`. The Runner delegates bind, TLS, panic recovery and drain to
  `httpserver` (`Start`, `StartListener`, `Running`): it serves TLS when the server's `TLSConfig`
  is non-nil, `Start` fails with `ErrNoCertificate` when that config carries no certificate, and an
  `*httpserver.PanicError` becomes a `*PanicError` naming the Runner.
- `update_guard.go` — `UpdateGuard` (`Boot`, `Confirm`), the interface `*selfupdate.Machine`
  satisfies, so the root `daemon` never imports `selfupdate`, and the steps `WithUpdateGuard` and
  `UseUpdateGuard` share. In `Run`, `bootUpdate` comes after the instance lock and the SIGHUP
  subscription and before the first `Start`, returning Boot's error or, for a rollback, an error wrapping
  `ErrRestartRequired` alone (an error beside a rollback is logged, never joined, since a join
  makes `RestartRequested` false), and `confirmUpdate` in `wait`, after `READY=1`, `serviceReady`
  and the watchdog, whose error is logged. Tests: `update_guard_test.go`.
- `observer.go` — `Observer`, `Event` and `EventKind`, the standard-library-only seam
  `WithObserver` installs: Runner starting, started, stopping, stopped and failed, reload started,
  applied, rejected and failed, and update booted, rolled back and confirmed. `observe` gives each
  Event, stamped from the Supervisor's clock, to every Observer synchronously on the goroutine that
  sees it, recovering and logging a panic (`msgObserverPanicked`) that never meets the panic policy;
  it does nothing without an Observer. Each `EventRunnerFailed` and `EventReloadFailed` carries the
  error Run returns and is given where that error is logged. `launched.observe` reaches the stop
  phase; `observedGuard` wraps the update guard in `New`, only when there is an Observer, to see
  `Boot`'s rollback and `Confirm`'s error. Under a Host, `hostObserver` (`usereload.go`) gives the
  reload and update Events to the Host's Observers: the kinds have the same text in both packages.
  Tests: `observer_test.go`.
- `restart.go` — `RestartRequested`, true only when every leaf of an error is `ErrRestartRequired`
  and none is a `*PanicError` or a `*host.PanicError`.
- `reload.go` — `Reloader[T]`, the optional interface of a Runner or a Host's member for applying a
  new configuration, `WithReload[T]`, which makes `Run` load and offer it on SIGHUP, and
  `reloadRound`, the one round both `Run` and `UseReload` run over their `reloadTarget`s. A load's
  error may quote a configuration value, so "reload rejected" logs a classification without its text
  or a panic value (`loaded.attrs`: `cause`, the type, and the operation and system error of an
  `*fs.PathError`, never its path) and `host.FieldErrorAttrs` of it, and the error itself goes to the
  Observers.
- `option.go` — `WithGrace`, `WithStartTimeout`, `WithHealth`, `WithPanicPolicy` (`PanicFail`,
  the default, or `PanicIsolate`), `WithInstanceLock`, which `New` rejects for an identity that
  fails `Validate`, `WithLogger`, `WithClock` (the clock seam, a `clock.Clock`), `WithReady` (the Ready seam), `WithSystemd`,
  `WithWindowsService`, `WithUpdateGuard` and `WithObserver`. Tests: `systemd_test.go`.
- `windows_service.go` — `WithWindowsService`'s behaviour: `Run` serves under the Windows service
  control manager when the process runs as a service, and exits with `WindowsRestartExitCode` for a
  requested restart and `WindowsFailureExitCode` for every other ending the SCM did not ask for
  (ADR-0034). The Supervisor fields `isWindowsService` and `runWindowsService` are its
  operating-system seams and `serviceReady` is called beside the systemd `READY=1`; `New` sets the
  first two to the host's and tests replace them. `windows_service_windows.go` holds the real ones
  on `golang.org/x/sys/windows/svc`, `windows_service_other.go` the stubs for every other GOOS.
  `scmSession` is the status protocol of the handler, which `UseWindowsService` (`usewindows.go`)
  shares. Tests: `windows_service_test.go`, `windows_service_other_test.go`.
- `supervised.go` — `UnderSupervisor(lookup, pid, label)`, the exact check that the process was
  started as the service: `SYSTEMD_EXEC_PID` equals the pid, `XPC_SERVICE_NAME` equals the label, or
  `hostIsWindowsService` reports a service (an error counts as not supervised). `underSupervisor`
  takes that check as a parameter for the test. Tests: `supervised_test.go`.
- `clock.go` — `withDeadline`, which is `context.WithTimeout` when `clock.IsSystem` reports the
  clock of `go.vipengele.org/commons/clock` as the real one, and otherwise returns its
  `clockContext`, the deadline context for any other clock. `Deadline` is the clock's
  deadline or the parent's when earlier, and `Err` is `context.DeadlineExceeded` when the clock's
  timer fires, the parent's error when the parent ends, or `context.Canceled` on cancel, whichever
  comes first. `health.Health` takes its own `clock.Clock` through `health.WithClock`.
  Tests: `clock_test.go`, and `ready_test.go` for `WithReady`.
- `daemontest/` — package `go.vipengele.org/daemon/daemontest`, the test kit (ADR-0086), written
  against the exported API only. It holds no clock: a test drives time with `clocktest.Manual` of
  `go.vipengele.org/commons/clock/clocktest`, passed to `WithClock`. `NewRunner` returns a
  scripted Runner (`FailStart`, `HangStart`, `IgnoreStop`, `StopErr`, `Order`) that records its
  calls. `Start` runs a Supervisor on `127.0.0.1:0` and registers a cleanup that releases every
  hang and then stops it.
- `systemd/` — package `go.vipengele.org/daemon/systemd` (ADR-0088). `notify.go` holds `Notify`
  and the state constants, `watchdog.go` `WatchdogInterval`, `listeners.go` `Listeners` and
  `UnknownName`. The seams are parameters of the unexported functions (`goos`, the write timeout
  for `notify`, and `firstFD` and `newFile` for `listeners`), never package variables; `Listeners`
  is called once per process. The in-process tests hand `listeners` the `File()` copies of real
  sockets through `newFile`, which is what coverage counts; the real-descriptor check re-execs the
  test binary to pass descriptors through `ExtraFiles`, and its coverage is not counted.
- `errors.go` — `PanicError` and the sentinel errors (`ErrRunnerExited`, `ErrStartTimeout`,
  `ErrReloadTimeout`, `ErrStopTimeout`, `ErrAlreadyRan`, `ErrRestartRequired`, `ErrAlreadyRunning`),
  and `AlreadyRunningError`, which matches `ErrAlreadyRunning`. A health check `New` fails to
  register returns the error of `AddAll`, which matches its `health.Err*` sentinel. `ErrNilFunc`
  is in `func.go`. `ErrNilServer`, `ErrNilListener` and `ErrNoCertificate` are in `http.go`,
  re-exports of the same values of `httpserver`: their messages are prefixed `httpserver:` and the
  Runner wraps them as `daemon: runner "<name>": `.
- `daemoncmd/` — `NewStatus`, the `status` command: an HTTP client of `/status` that prints the
  snapshot as tables through `cli/spec/table`, or as the same JSON through `envelope.Write` when
  the App's output is JSON, and returns `spec.Reported(ErrNotOK)` when the daemon is not ok.
  `testdata/status.keys` pins its JSON keys; with an update in the snapshot it adds a table of the
  update's state and error. `update_status.go` holds `NewUpdateStatus`, the flat `update-status`
  command: it asks the daemon's `/status` first and then the fallback `health.UpdateReporter`, on a
  transport error, timeout, resolve error, non-200 answer, unreadable body or a snapshot without
  `update`, never on a cancelled parent context. It prints the flat JSON of `source` (`daemon`,
  `store` or `none`), the update's keys and `daemon_error`, and returns
  `spec.Reported(ErrUpdateNotOK)` for `rolled_back`, `unknown` or an update carrying an error.
  `testdata/update-status.keys` pins its JSON keys. `service.go` holds the service commands:
  `NewService`, the `service` group of install, uninstall, start, stop, restart and status, and
  `NewInstall`, `NewUninstall`, `NewStart`, `NewStop`, `NewRestart` and `NewServiceStatus` for
  flat mounting (a tool mounting `NewServiceStatus` beside `NewStatus` sets its `Name`). Each
  calls its `ManagerFunc` once per run; every command but status calls `CheckPrivileges` first.
  install runs `Prepare`, the `WithBeforeInstall` hooks, `Install`, the `WithAfterInstall` hooks
  and `Status`; every `ServiceOption` is install-only. A `ManagerFunc` error matching
  `service.ErrContainer` becomes one error carrying `ContainerError.Instead`; other errors are
  returned unchanged. `testdata/service-status.keys` pins the status JSON keys; the tests run
  against a fake `service.Manager` in `service_test.go`. `update.go` holds `NewUpdate(UpdateConfig)`:
  `updatecmd.Commands` with the `Machine` as the Config's `BackupGuard` and an
  `updatecmd.WithInstalled` hook that records the update with `Machine.Begin` (rolling the install
  back when that fails), then, when the installed path and `ServiceBinary` resolve to the same file
  and the service is running, calls `Restart` and polls `Status` every 500ms on `UpdateConfig.Clock` (a `clock.Clock`, nil meaning `clock.System()`) until
  running or `StartTimeout` (default `DefaultStartTimeout`, 15s); a restart error, failed, not
  installed or a timeout fails the command. Every other state, an unmanaged binary
  (`ErrNotInstalled`, `ErrContainer`, `ErrUnsupported`, not installed, another path) and a
  `ManagerFunc` error are messages with exit 0. Its tests (`update_test.go`, the symlink case in
  `update_unix_test.go`) run a real update against `updatetest`, never with `t.Parallel`, and drive
  the poll with `clocktest.Manual`.
- `selfupdate/` — package `go.vipengele.org/daemon/selfupdate`, the state machine of a daemon's
  update of its own binary (idle, pending, confirmed, rolled_back) over a `Store`, with `FileStore`
  as the locked JSON-file implementation; read its `doc.go` and ADR-0033. `FileStore` passes
  `WithInheritedOwner` to `state.SaveJSON` and to `filelock.New`, so a record or lock that an update
  run as root creates stays usable by the unprivileged account of the service.
  `store_owner_unix_test.go` boots as that account in a child process and skips unless it runs as
  root, as the `test as root` step of `ci-test.yml` does, which names it. A rollback restores the
  backup binary before it records `rolled_back`; `rollback_windows.go` moves the running binary
  aside instead of overwriting it. Versions compare with a leading `v` ignored on both sides.
  `apply.go` holds `(*Machine).Apply`, the one apply path, which the Runner's cycle calls too: it
  records the update pending with `Begin` from an `update.BeforeInstall` hook (ADR-0035), before
  the swap, and gives `update.Config.Apply` a call-scoped `BackupGuard` (`applyGuard`) that answers
  as the Machine until that `Begin` succeeds and then does not count its own record, so the
  install is not refused while every other Config guarded by the Machine stays refused. A refused
  `Begin` (`ErrUpdatePending`) installs nothing; an install failing after `Begin` is settled with
  `Abandon` (`ErrNoPendingUpdate`, `ErrUpdateRunning`), unless it is an `*update.RestoreError`,
  which stays pending for `Boot`. On success it runs the post-update hooks and logs their failure,
  logs a warning when `daemon.UnderSupervisor` is false, and returns an error wrapping
  `ErrRestartRequired` alone. `WithLogger` and `WithSupervisorCheck` (label and environment lookup)
  are its options; its unexported `apply` takes the `installFunc` seam tests use to fake an install.
  Tests that run a real Apply never call `t.Parallel` (a forked staged binary fails with `ETXTBSY`)
  and compare the installed bytes with `updatetest.ReleaseExecutable`. `NewRunner[T]` (`cycle.go`)
  returns the `Runner[T]`, a `daemon.Runner` and `Reloader[T]` that checks on a schedule
  (`runner.go`, the scheduler; `jitter.go`; `settings.go`, the `interval` and `auto_apply` keys;
  `options.go`, `RunnerOption`, with `WithRunnerLogger` and `WithRunnerClock`) and ends with an
  error matching `daemon.ErrRestartRequired` after an install, keeping the backup for the
  Machine's rollback.
  A check installs a version that `Boot` or `MarkFailed` settled as rolled back only once `Record.retryAt`
  (`record.go`) has passed, a wait that grows with `FailedRounds`; `Begin` and `Machine.Apply` never
  wait.
  `report.go` holds `Reporter`, which turns the `Store`'s record into a `health.UpdateReporter` and
  only reads it (`Load`), and `ReleaseInfo`, the channel and watermark as strings from the
  consumer's `release` func. The consumer wires it twice: `health.WithUpdateReporter(selfupdate.Reporter(store, release))` on the daemon side
  and `daemoncmd.NewUpdateStatus(resolve, selfupdate.Reporter(store, release))` on the CLI side.

- `telemetry/` — not a package of this module: the nested project `go.vipengele.org/daemon/telemetry`
  (ADR-0060), with its own `go.mod`, tags `source/daemon/telemetry/vX.Y.Z` and `AGENTS.md`. It
  adapts a daemon to `telemetry/core` through `WithObserver` and requires this module; this module
  never imports it, so it stays free of the OpenTelemetry SDK. `./...` run here leaves it out: build,
  test and lint it from `source/daemon/telemetry`.

## The companions of a Host

Each `Use*` function adds a `host.Companion` that shares its behaviour with the Supervisor's Option of
the same name. `host` is required at its last tag and developed through the root `go.work`; it never
imports this module. The Orders are the constants of `uselock.go`:

| Order | Companion | File |
|---|---|---|
| `OrderFirst`, as added | `windows-service`, `instance-lock` | `usewindows.go`, `uselock.go` |
| `OrderFirst+1` | `reload`: takes SIGHUP | `usereload.go` |
| `OrderFirst+2` | `update-guard`: `Boot` | `useupdate.go` |
| `OrderFirst+3` | `health` | `usehealth.go` |
| `OrderFirst+4` | `systemd` | `usesystemd.go` |
| `OrderLast` | `update-confirm`: `Confirm` | `useupdate.go` |

- `Boot` runs with the lock held and SIGHUP taken: a second instance must not count a boot attempt,
  and a SIGHUP must not end the process in the middle of a rollback.
- A running `Boot` is never abandoned: `bootCompanion.Observe` waits for it at its own
  `host.EventMemberStopping`, past the grace period too, so the lock is released and `Run` returns
  only after it. `host.EventStopping` keeps a `Boot` that has not begun from beginning. `Boot` calls
  `Host.Observe` during that wait, so an `Observe` must never need the Host's goroutine to go on.
- The Host calls the members that are Observers in start order. That puts health up to date before
  `READY=1`, and `Confirm` after it and the running status.
- `Confirm` runs in the goroutine of `update-confirm`, never in `Observe`: a guard may wait on its
  context, and `Observe` is called on the Host's goroutine, which would then see no stop. Once
  `host.EventReady` came, `Confirm` is called even when the stop has begun, since a Host left with
  only companions stops at once and an unconfirmed update is rolled back in the end. `Stop` ends its
  context after `confirmStopMargin`, or with the grace period.
- Every member observes from the beginning of the start phase, so `Observe` may come before the
  companion's own `Start`, or with no `Start` at all when an earlier member fails. `Stop` may overtake
  a `Start` that was given up on, so `Start` acquires nothing once `Stop` was called.
- `update-confirm` is stopped before the members started before it, so after those a Task adds later.
  The other companions are stopped nearly last, and once the grace period is spent `Stop` is not
  waited for. What must happen as the stop phase begins, or before `Run` returns, hangs on
  `host.EventStopping` or on the companion's own `host.EventMemberStopping`. At the latter
  `usewindows.go` always ends the service and waits for the SCM, whatever is left of the grace period,
  since whether the Host will wait for `Stop` is not known yet. It tells its own event from that of a
  namesake in a Group by the execution context, which for its own is the Host's.
- `Host.Observe` calls the companion's own `Observe`, so no lock is held across it.
- The Host takes an exit whose error holds a `*host.PanicError` anywhere for a panic, which
  `PanicIsolate` does not let stop anything. A failed `Reload` is always fatal, so
  `withoutHostPanic` turns it into a `*PanicError`.
- Events name a member, and members of different Groups may share a name. `usehealth.go` therefore
  counts by name, and calls no `CheckHealth` before every member of the name has started.
- Tests run a `host.Secondary()` Host in a `testing/synctest` bubble, and outside one when they read
  a systemd socket, which a bubble cannot wait on. The helpers are in `uselock_test.go` (`hosted`,
  `runHost`) and `usereload_test.go` (`hostEvents`, `reloadBench`).

The hardened `*http.Server` the HTTP Runner serves is built by `go.vipengele.org/httpserver`, a
project of its own (ADR-0049).

## The seams

- Clock: under a Host the companions read `Host.Clock`. Otherwise the seam is `clock.Clock` of `go.vipengele.org/commons/clock` (ADR-0040), defaulting to
  `clock.System()`. `WithClock` sets the Supervisor's start timeout, grace period and reload
  deadline, `health.WithClock` `health.Health`'s, `selfupdate.WithClock` and `WithRunnerClock` the
  Machine's and the Runner's, and `daemoncmd.UpdateConfig.Clock` the restart poll; nil means the system
  clock, except that `daemon.WithClock(nil)` is an error from `New`. A test passes a
  `clocktest.Manual` and advances it. `Manual` fires a deferred call synchronously inside
  `Advance`, so the selfupdate Runner's timer callback hands each cycle to its own goroutine.
- Ready: `WithReady` is called once per `Run`, after every `Start` has returned, synchronously on
  `Run`'s goroutine.
- Observer: `WithObserver` adds Observers in order; Run calls each synchronously, and calls may
  come from more than one goroutine, so an Observer is safe for concurrent use.
- Environment: `UseSystemd` reads `Host.LookupEnv`; `WithSystemd` and the `systemd` package take a `lookup func(key string)
  (string, bool)`, never `os.Getenv`; a test passes a map-backed one.

## The `service` package

`go.vipengele.org/daemon/service` fronts the operating system's service manager (systemd on linux,
launchd on darwin, the service control manager on windows; no other GOOS has a driver) behind the `Manager` interface: `Prepare`, `Install`,
`Uninstall`, `Start`, `Stop`, `Restart`, `CheckPrivileges` and `Status`, each taking only a context. Read its `doc.go` first and
`docs/adr/0082-service-drivers-are-selected-at-runtime.md`.

- `manager.go` — `Manager` and `New(cfg, opts...)`, which checks, in order, the `WithIdentity`
  identity (`ErrInvalidConfig`), whether the process runs in a container (`*ContainerError`), the
  `Config` against the target GOOS, the `WithSystemdHardening` override, the `WithSystemdNotify`
  watchdog and the `WithLaunchdLogs` paths (`ErrInvalidConfig`), and then switches on the GOOS to
  select the driver: systemd on linux, launchd on darwin, the SCM on windows, `ErrUnsupported` on every other GOOS. `sleepContext`, the launchd driver's `sleep`, waits on a timer or the context.
- `option.go` — `Option`, `WithGOOS`, `WithIdentity`, `WithContainer`,
  `WithSystemdHardening`, `WithSystemdNotify` and `WithLaunchdLogs`; `""` means `runtime.GOOS`,
  `"windows"` applies the Windows rules and every other value the POSIX rules. `WithLaunchdLogs`
  paths are validated on every GOOS (POSIX absolute, no control characters, valid UTF-8) and the
  systemd driver ignores them.
  `WithContainer` replaces container detection and wins over the environment and `WithIdentity`;
  without it, `New` asks `paths.InContainerFor` with the identity and `paths.InContainer` without
  one.
- `config.go` — `Config` (`Name`, `Description`, `Binary`, `Args`, `Env`, `WorkingDir`, `User`,
  `Scope`) and `Validate`.
- `state.go` — `State` (unknown, not installed, stopped, starting, running, failed) and `Status`.
- `errors.go` — the sentinel errors, `ErrInvalidConfig`, `ErrUnsupported`, `ErrNotInstalled`,
  `ErrPrivilegesRequired`, `ErrManagerUnreachable` and `ErrContainer` among them, and
  `ContainerError`, which matches `ErrContainer` and carries the `Instead` advice.
- `hardening.go` — `Hardening`, `DefaultHardening(Scope)` and its validation; set with
  `WithSystemdHardening`, which `New` validates on every GOOS and the non-systemd drivers, launchd
  among them, ignore (`docs/adr/0028-driver-specific-settings-are-options-not-config-fields.md`).
- `systemd.go`, `systemd_unit.go`, `systemd_status.go` — the systemd driver: the unexported
  `systemd` struct, the unit rendering and `Status`. `systemd.go` also holds what both drivers
  share: `execRunner`, whose allowlist is `systemctl`, `launchctl` and `id`, `exitCode`,
  `writeFileAtomic` and `checkAccount`.
- `launchd.go`, `launchd_plist.go`, `launchd_status.go` — the launchd driver: the unexported
  `launchd` struct with `Prepare`, `Install`, `Uninstall`, `Start`, `Stop`, `Restart` and
  `CheckPrivileges`, the property list rendering with the default log paths, and `Status`.
- `windows.go`, `scm_windows.go`, `scm_other.go` — the Windows driver. `windows.go` holds the
  driver, written against the unexported `scm` seam (`elevated`, `connect`, and the `scmManager`
  it returns) with `scmErrno` Win32 codes that an implementation wraps so the driver tells them
  apart with `errors.Is` on any host. `scm_windows.go` is the real `scm` on
  `golang.org/x/sys/windows/svc/mgr` and `registry`; `scm_other.go` is the stub whose every call
  fails with `ErrUnsupported`.
- `export_test.go` — `WithLookupEnv`, the test-only seam for the environment container detection
  reads.

Conventions of the package:

- Validation follows the target GOOS, never the host's: no `filepath.IsAbs`. The rules come
  from the target GOOS; `runtime.GOOS` is only the default target (`New` without `WithGOOS`, and
  `Config.Validate`). Tests render and validate any OS's service on any host through `WithGOOS`.
- Build tags only where an operating-system call needs one: `scm_windows.go` and `scm_other.go`
  (`!windows`) hold the SCM calls and everything else in the package builds on every GOOS. The
  Windows driver is tested on any host against a fake `scm` (`windows_test.go`); only
  `service_windows_test.go` runs against the real SCM, and builds `testdata/winsvc` by its explicit
  path. Tests that need POSIX (`systemd_posix_test.go`, `launchd_posix_test.go`,
  `systemd_exec_posix_test.go`) are `!windows` files.
- `State` names go through `switch` in `String`, `MarshalText` and `UnmarshalText`, never a
  package-level table: `gochecknoglobals` is enabled.
- `Validate` returns `errors.Join` of `ErrInvalidConfig`-wrapped violations in a fixed order: fields
  in declaration order, `Args` by index, `Env` by sorted key.
- Every test passes `WithContainer` (or `WithLookupEnv` with a forced `<PREFIX>_CONTAINER`, or a
  `container` variable) so that no test result depends on the host being a container.
- Standard library only, apart from `go.vipengele.org/cli/spec` and `cli/spec/paths`, for
  `spec.Identity` and container detection, `go.vipengele.org/daemon` for the exit codes, and
  `golang.org/x/sys` for the SCM (`scm_windows.go` only).

The systemd driver:

- Scopes. A system unit lives in `/etc/systemd/system`, is driven by `systemctl`, is `WantedBy=
  multi-user.target` with `After=`/`Wants=network-online.target`, and `Install`, `Uninstall`,
  `Start`, `Stop`, `Restart`, `Prepare` and `CheckPrivileges` need root (`ErrPrivilegesRequired`). A user unit lives in
  `$XDG_CONFIG_HOME/systemd/user` (default `$HOME/.config/systemd/user`), is driven by
  `systemctl --user`, is `WantedBy=default.target` with no network ordering, and needs no root;
  `Config.User` must be empty with `ScopeUser` on POSIX. `Type=simple` by default, `Type=notify`
  (plus `WatchdogSec=` in whole ms) with `WithSystemdNotify`; `Restart=always` and `RestartSec=5`
  are fixed.
- `Install` is: privileges, account check (`id -u -- <user>` for a system unit with a `User`; the
  driver never creates an account, a missing one fails before anything is written, a missing `id` is
  `ErrUnsupported`), `Prepare` (creates the unit directory only), atomic write (temp file, chmod
  0644, rename), `daemon-reload`, `enable`, `restart`. Never `enable --now`: it leaves an already
  running service on its old unit and binary, while `restart` starts a stopped service and replaces
  a running one, so `Install` also applies an update.
- `Uninstall` with no unit file is `ErrNotInstalled`. A failing `disable --now` does not stop the
  removal of the unit file and the `daemon-reload`, and `Uninstall` then returns an error saying the
  disable failed; data and the account stay. `Start`, `Stop` and `Restart` (`systemctl restart`,
  which starts a stopped unit) are `ErrNotInstalled` without a unit file.
- Escaping: values are escaped, never rejected.

  | Directive | Rule |
  |---|---|
  | `ExecStart=` | each word double-quoted, `\` and `"` backslash-escaped, `%` to `%%`, `$` to `$$`, an empty argument is `""` |
  | `Environment=` | one line per key in sorted order, `"K=v"` quoted and escaped, `%` to `%%`, no `$$` (systemd does not expand variables there) |
  | `ReadWritePaths=` | each path a quoted word, `%` to `%%` |
  | `WorkingDirectory=` | raw, `%` to `%%`, and a `/` appended when it ends in `\`, which names the same directory |
  | `Description=` | raw, `%` to `%%`, and a trailing run of `\` dropped; no line when nothing is left |

  systemd joins a line ending in an unescaped `\` with the next one, so no rendered line ends in
  `\` (`checkNoContinuation` runs over every golden). Newlines never reach a raw value: `Validate`
  rejects control characters. `Environment=` values are readable by every local account (the unit
  is 0644 and `systemctl show` reports them), so `Config.Env` must not carry secrets.

- Hardening: system defaults are `NoNewPrivileges`, `PrivateTmp`, `ProtectSystem=full`,
  `ProtectHome=read-only`, `ProtectKernelTunables`, `ProtectControlGroups` and `RestrictSUIDSGID`; a
  user unit gets `NoNewPrivileges` only, because sandboxing directives in a user unit need
  unprivileged user namespaces. When `ProtectSystem` or `ProtectHome` is set, `WorkingDir` is
  appended to `ReadWritePaths`.
- `Status` is one `systemctl show --property=...`. `ActiveState` maps to a `State`; `Result=success`
  passes `restarts=0` to `resolve`, so a restart after a clean exit (an update, or a requested
  restart that `restart.go` turns into exit 0) reads Starting, not Failed, while a crash loop reads
  Failed with a `journalctl` hint. A missing `NRestarts` (systemd before 235) counts as 0. When
  `systemctl --user` cannot reach the user manager (`sudo -u`, cron, no session), `Status` returns
  `StateUnknown` with a `Detail` and `ErrManagerUnreachable`. Lingering is never turned on; for a
  user unit `Detail` says it is off when `/var/lib/systemd/linger/<user>` is absent. A missing
  `systemctl` is `ErrUnsupported`; `New` never probes.
- Test seam: each driver struct holds its operating-system touch points as fields: `systemd` has
  `run func(ctx, argv) ([]byte, error)`, `euid`, `lookupEnv`, `lingerDir` and `systemDir`;
  `launchd` has `run`, `euid`, `uid`, `lookupEnv`, `sleep func(ctx, d) error` and `daemonDir`.
  `New` fills in the real ones and tests build the structs with fakes. There is no exported seam and
  no package-level variable (`gochecknoglobals` and `depguard` apply to tests).
- Goldens are `testdata/systemd/*.golden` and `testdata/launchd/*.golden`; `go test ./service
  -update` (from `source/daemon`) rewrites them. The flag is registered in `TestMain` in
  `main_test.go`. `testdata/launchd/print-*.txt` are `launchctl print` and `print-disabled` outputs
  transcribed from public macOS output, not captured on a machine (`testdata/launchd/README.md`).

The Windows driver (ADR-0034): a service is created in the SCM with a single restart recovery
action (5 s delay) answering a non-zero exit, which is why a supervisor under `WithWindowsService`
exits non-zero for a requested restart (`WindowsRestartExitCode`) and the driver's `Status` reads
that as starting. Every wait on the SCM (a service marked for deletion, a stopping service) is
bounded by `windowsWaitTimeout` and polled every `windowsPollInterval`. `Restart` is `Stop`'s
`stopAndWait`, which outlasts a recovery delay, followed by a start; a service not in the SCM is
`ErrNotInstalled`. Windows rules for `Config` (`User` as an account, `ScopeUser`, `WorkingDir`)
live in `config.go` and `manager.go`.

The launchd driver:

- Scopes. The label is `Config.Name`. `ScopeSystem` is a LaunchDaemon in the `system` domain,
  `/Library/LaunchDaemons/<Name>.plist`, with `UserName` from `Config.User` (root when empty);
  `Prepare`, `Install`, `Uninstall`, `Start`, `Stop`, `Restart` and `CheckPrivileges` need root
  (`ErrPrivilegesRequired`). `ScopeUser` is a LaunchAgent in `gui/<uid>`, `$HOME/Library/LaunchAgents/<Name>.plist`, needing no
  root. A user service is an agent because only an agent reaches the user's Keychain; the `gui`
  domain exists only while the user is logged in to the GUI (not over ssh or `sudo -u`), and
  `launchctl print gui/<uid>` failing is `ErrManagerUnreachable`. System-wide agents in
  `/Library/LaunchAgents` are not supported. There is no lingering: an agent runs only while its
  user is logged in to the GUI.
- `Install` is: privileges, account check (`id -u -- <user>` for a daemon with a `User`), the gui
  domain check for an agent, `Prepare` (the plist directory and the log directories, 0750), atomic
  plist write (0644), `launchctl enable`, `bootout`, a poll of `launchctl print` every 250 ms for up
  to 5 s until the job is unloaded, `bootstrap`. Booting out and bootstrapping again is the launchd
  form of systemd's enable-then-restart: a changed plist or binary takes effect. A failing
  `bootstrap` leaves the plist installed and the job unloaded; `Start` loads it. Nothing is rolled
  back.
- `Stop` is `bootout` plus the unload wait, because `KeepAlive` relaunches a killed process; the job
  stays installed and enabled. `Start` is `kickstart` when the job is loaded and `bootstrap` when it
  is not; `Restart` is `kickstart -k` when it is loaded and the same `bootstrap` when it is not,
  since a job `Stop` booted out is unloaded and `kickstart -k` fails on it. `Uninstall` is
  `bootout`, `disable` and the plist removal; a failing `bootout` or `disable` does not keep the
  plist, and the logs stay. `Start`, `Stop`, `Restart` and `Uninstall` without a plist are
  `ErrNotInstalled`; a missing `launchctl` is `ErrUnsupported`.
- Exit codes: 113 is a service the domain does not hold, 3 (`ESRCH`) the same from `bootout` and
  older releases, and both count as not loaded; 5 (`EIO`) from `bootstrap` names a race with an
  unfinished bootout. These come from public reports and are not checked on hardware: there is no
  macOS runner.
- `Status` reads `launchctl print <domain>/<label>` and `launchctl print-disabled <domain>`. No
  plist is `StateNotInstalled` with no command run; exit 113 or 3 is `StateStopped`;
  `state = running` with a `pid` is `StateRunning`, any other loaded state `StateStarting`. `runs` minus one counts as
  restarts only when the last run failed (a non-zero `last exit code` or a `last terminating
  signal`), so a relaunch after a clean exit reads Starting, a crash loop Failed with a `Detail`
  naming the log file or files. Nested blocks of the `print` output are skipped. Output `Status`
  cannot read is `StateUnknown` with a `Detail` and no error; a failing `print-disabled` keeps the
  state with `Enabled` false, a `Detail` and the error.
- Plist keys, in order: `Label`, `ProgramArguments`, `EnvironmentVariables` (sorted, absent when
  empty), `WorkingDirectory` (absent when empty), `UserName` (daemon only, absent when empty),
  `RunAtLoad`, `KeepAlive` (plain `true`, so a self-update's exit 0 is relaunched), `ThrottleInterval`
  5 (as `RestartSec=5`), `StandardOutPath`, `StandardErrorPath`. Every string goes through
  `xml.EscapeText`. Logs default to one file for both streams, `$HOME/Library/Logs/<Name>/<Name>.log`
  for an agent and `/Library/Logs/<Name>/<Name>.log` for a daemon; `WithLaunchdLogs` overrides each
  stream. The plist is 0644 and readable by every local account, so `Config.Env` must not carry
  secrets there either.

## The `servicetest` package

`go.vipengele.org/daemon/servicetest` proves a consumer's Linux service binary under a real systemd:
`Run(t, Target)` boots a podman container with systemd as PID 1 for the `Config.Scope` and drives
install, kill, reinstall, crash loop and uninstall through `service.New`. Read its `doc.go` first and
`docs/adr/0090-the-service-harness-drives-the-library-in-a-podman-systemd-container.md`.

- `servicetest.go` — `Target`, `Run`, `SkipUnlessEnabled` and the scenarios; `podman.go` the podman
  command (`SERVICETEST_PODMAN`) and container lifecycle; `image.go` and `Containerfile` the image.
- `driver/` — `package main`, the program the harness runs in the container: it calls `service.New`
  with the options rebuilt from the request, then `Install`, `Uninstall` or `Status`.
  `internal/wire` holds the request and response both sides import.
- Environment: `SERVICETEST=1` runs the containers, otherwise `Run` skips; with it set, an unusable
  podman fails, never skips. `SERVICETEST_PODMAN` is `podman` (the default) or `sudo podman`, which runs it
  rootful; any other value fails the test, because each `exec` call names a constant program.
- `depguard` allows `go.vipengele.org/daemon/servicetest/internal/wire$` for `servicetest` and
  its driver, besides the list in Conventions.
- The harness builds the driver from the caller's module with
  `GOOS=linux CGO_ENABLED=0 go build go.vipengele.org/daemon/servicetest/driver`. That fails under
  `vendor/` or outside a module; set `Target.Driver` to a prebuilt Linux driver then.
- The Containerfile pins its Debian base by digest, and nothing bumps it: the steps are in the
  file's header comment, and `Target.BaseImage` overrides the base.
- Coverage comes from the tests that run the harness against a fake runner; the containers do not
  run in the coverage suite. The repo's own `TestSupervisor` runs only in the `test-supervisor` job
  of `ci-test.yml`.

## Conventions

- The root `daemon` package is not stdlib-only: it requires `go.vipengele.org/filelock`,
  `go.vipengele.org/httpserver` (the HTTP Runner's serving mechanics and, through
  `httpserver/health`, the health model) and
  `go.vipengele.org/cli/spec` (for `spec.Identity` and `cli/spec/paths`) and
  `go.vipengele.org/commons` (for `commons/clock`, the clock seam, `commons/envelope` and `commons/logging`, the redacting logger every `WithLogger` takes), which brings in `golang.org/x/sys`
  indirectly. Only `daemoncmd` imports any other `cli/spec` package. `go.vipengele.org/update` is
  required for `selfupdate` and `daemoncmd`; the root package imports neither it nor `selfupdate`.
- The grace period's context is made with `context.WithoutCancel` of the run context, so it keeps the run's execution node and never inherits its cancellation.
- Work that outlives `Start` is never bound to the start context, which is cancelled when the start
  phase ends: `Func` and the HTTP Runner derive theirs with `context.WithoutCancel`.
- The package handles only SIGHUP, and only under `WithReload` or `UseReload`: the context
  passed to `Run` drives shutdown, and SIGINT and SIGTERM stay with the caller (`cli/core` owns them).
- No package-level mutable state: `gochecknoglobals` is enabled (sentinel errors are allowed).
- `source/daemon/.gitattributes` keeps the golden and recorded-output fixtures LF on every
  platform; they are compared byte for byte or parsed line by line, so a CRLF checkout fails them.
- `depguard` forbids importing `github.com/spf13/cobra` and `go.vipengele.org/cli/core` anywhere,
  and, in every file outside `daemoncmd/`, any `go.vipengele.org/` package but the module's own
  `daemon`, `daemon/service` and `daemon/systemd`, `cli/spec`, `cli/spec/paths`, `filelock`, `host`,
  `httpserver`, `httpserver/health`, `commons/clock`, `commons/envelope`, `commons/execctx` and
  `commons/logging`; in the root package's tests also `commons/clock/clocktest`, `commons/execctx/execctxtest` and `commons/logging/logtest` (rule
  `root-tests-also-import-the-test-kits`). A depguard `pkg` entry matches by prefix, so a `/**` suffix matches nothing.
- `selfupdate/` has its own depguard rule: the same list plus `go.vipengele.org/cli/spec/version`,
  `go.vipengele.org/cli/state`, which its file store writes through, and `go.vipengele.org/update`,
  which `Apply` and the Runner install through; `go.vipengele.org/commons/clock`,
  `go.vipengele.org/httpserver/health`, `go.vipengele.org/commons/envelope` and
  `go.vipengele.org/commons/logging`; its tests also import
  `go.vipengele.org/daemon/daemontest`, `go.vipengele.org/update/updatetest`,
  `go.vipengele.org/commons/clock/clocktest` and `go.vipengele.org/commons/logging/logtest`. It imports the root
  `daemon` for `Runner` (ADR-0086); the root rule allows neither `selfupdate` nor
  `update`, so the root `daemon` never imports them. Its tests are internal (`package selfupdate`);
  the runner and cycle tests use `clocktest.Manual`, the others hand-written Runners.
- `daemoncmd/` has its own depguard rule: the module's own `daemon`, `daemon/service` and
  `daemon/selfupdate`, `cli/spec`, `cli/spec/table`, `update`, `update/updatecmd`, `commons/clock`, `httpserver/health`, `commons/envelope` and `commons/logging`; its
  tests also import `daemoncmd` itself, `daemontest`, `cli/spec/speccheck`, `update/updatetest`,
  `commons/clock/clocktest` and `commons/logging/logtest`.
- A consumer protects the backup of a pending update on Windows only by building one
  `update.Config` with `BackupGuard` set to the Machine and passing it both to `NewUpdate` and to
  the pre-run `RemoveStaleBackup` hook of `UpdateCheckHooks`; `NewUpdate` sets the guard on its own
  copy and cannot enforce this.
  `daemoncmd/example_test.go` (`Example_selfUpdate`) wires the whole flow: the shared Config, `NewUpdate`,
  `WithUpdateGuard` and a Runner that stands in for `Machine.Apply` with an error of the shape
  Apply returns (wrapping `ErrRestartRequired`), so `Run` ends with `RestartRequested` and the
  process exits 0. A real Apply needs a signed release served over HTTP, so
  `selfupdate/apply_test.go` exercises it, including the Supervisor case.
- The instance lock is released only after every Runner has stopped or been abandoned at the end
  of the grace period, never between two Stops.
- The `/status` body and the `status` command's JSON are byte-identical: both are written by
  `envelope.Write` with the same schema, which `TestStatusJSONIsTheHandlerBody` in
  `daemoncmd/status_test.go` pins.
- A new `Run` outcome is documented in the `Errors` section of `doc.go` and tested in
  `supervisor_test.go`, or, for the instance lock, `supervisor_instance_test.go`, and, for reload,
  `reload_test.go` (the real SIGHUP in `reload_signal_test.go`). Log records are tested in
  `logging_test.go`.
- `daemon`'s own tests cannot import `daemontest`: it imports `daemon`, an import cycle. They use
  their own fakes.
- `depguard` lets only `daemoncmd` import `daemontest`, so `daemontest`'s own tests are internal
  (`package daemontest`).
- `gochecknoglobals` covers test files too.
- Every `daemontest` hang must be released (`Runner.Release`, done by the `Start` cleanup): an
  unreleased one is an abandoned goroutine (ADR-0071).
- A `daemontest.Start` call with a `HangStart` runner does not return until the start timeout, so
  start-timeout tests drive `daemon.New(...).Run` directly.
