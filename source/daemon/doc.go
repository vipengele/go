// Package daemon runs the long-running work of a process as Runners under a Supervisor, and
// keeps a second instance of the same tool from running beside it. Its subpackage daemoncmd holds
// the commands a tool built on cli/spec uses to manage its daemon.
//
// A Runner is one unit of long-running work. Start returns once the Runner is ready, leaving its
// work running; an error or a panic from Start means it failed to start. Done closes once the
// Runner has exited and Err then reports why. Stop asks it to exit and returns once it has
// released everything it holds. A Runner knows nothing of its siblings. A Supervisor, built with
// New from a list of Runners and Options, starts them together and stops them together; Run
// blocks until every Runner has been stopped.
//
// # Companions of a Host
//
// A program run by a host.Host of go.vipengele.org/host has no Supervisor and adds what a daemon
// needs from the operating system as companions, each with one call before Run:
//
//	h, err := host.New()
//	if err != nil {
//		return err
//	}
//	daemon.UseWindowsService(h)
//	daemon.UseInstanceLock(h, identity, paths.Options{})
//	daemon.UseUpdateGuard(h, machine)
//	daemon.UseHealth(h, registry)
//	daemon.UseReload(h, load)
//	daemon.UseSystemd(h)
//	h.Add(members...)
//	err = h.Run(ctx)
//	if daemon.RestartRequested(err) {
//		return nil
//	}
//	return err
//
// They do for the members of the Host, those of its Groups included, what WithInstanceLock,
// WithReload and so on do for the Runners of a Supervisor: a member may be a Reloader or a
// HealthChecker, and asks for a restart with ErrRestartRequired. UseWindowsService and
// UseInstanceLock are called first, in that order; the others start in an order of their own,
// wherever they are called. The start timeout, the grace period, the clock, the logger, the panic
// policy and the Observers are the Host's. A Boot of the update guard counts against the start
// timeout, and SIGHUP is taken once the lock is held, before that Boot. The sections below are
// about a Supervisor; each Use function says what holds for a Host.
//
// # Order
//
// A Runner may have a method Order() int; one without it has Order 0. The Supervisor starts the
// Runners in ascending Order, Runners of equal Order in the order given to New, and stops them in
// the reverse of that start order, so a Runner is stopped before the Runners it depends on.
//
// # Start
//
// Run calls each Runner's Start in turn and waits for it to return before calling the next. Every
// Start shares one context, which carries the values and the cancellation of the context passed
// to Run and is cancelled when the start phase ends, so work that outlives Start must not be bound
// to it. The whole phase is bounded by the start timeout, thirty seconds unless WithStartTimeout
// sets another.
//
// A Start that returns an error or panics is a start failure. A Start still running when the
// start timeout expires is ErrStartTimeout naming it. The context passed to Run cancelled during
// the phase ends it without a failure. In each case no further Start is called and shutdown
// begins, stopping the Runners whose Start was called.
//
// # Execution context
//
// The Runners share one execution context, a child of the process's static root, which holds the
// service name WithServiceName sets, or else the root's. It holds no Correlation ID, even when Run
// is given the context of a command that has one: a Runner is no operation, and one ID would cover
// everything the process does. A Runner starts one for each operation it performs, with
// execctx.NewUnitOfWork.
//
// Run never starts the static root. The Execute functions of go.vipengele.org/cli/core do; any
// other main calls execctx.Start once, before Run:
//
//	if err := execctx.Start(nil, execctx.WithServiceName("orders")); err != nil {
//		// ...
//	}
//	err := sup.Run(ctx)
//
// With no root started, as in a test, the Runners run under a child of the execution context Run
// is given and inherit its properties, service name and Correlation ID.
//
// # Ready
//
// WithReady registers a function Run calls once, after every Runner's Start has returned, as the
// Supervisor begins waiting for shutdown. It runs synchronously on Run's goroutine, so one that
// blocks blocks Run, and it is not called when the start phase fails or ends early.
//
// # Shutdown
//
// Once every Runner has started, shutdown begins when the context passed to Run is done or when a
// Runner exits, which its Done reports. An exit before shutdown is a failure: ErrRunnerExited when
// Err is nil, otherwise Err naming the Runner.
//
// Each Runner whose Start was called is then stopped in reverse start order. Stop is called
// exactly once on each, including one whose Start failed, panicked or has not returned. After Stop
// returns the Supervisor waits for Done to close, or, for a Runner whose Start has not returned,
// for Start to return; the return of Stop alone is never taken as the Runner having exited.
//
// The Runners share one grace period for the whole shutdown, ten seconds unless WithGrace sets
// another. It is shared, not a budget per Runner. A Runner whose Stop returns an error, or whose
// Stop, Done or Start is still pending when the grace period ends, is reported as ErrStopTimeout,
// and once it has ended Run no longer waits for the Runners after it. An abandoned Stop or Start
// may still be running when Run returns.
//
// # Clock
//
// The start timeout, the grace period and the deadline of a reload round are measured against a
// clock.Clock, from go.vipengele.org/commons/clock: clock.System() unless WithClock sets another.
// A Runner reads the deadline of the context it is given from that clock, and the context reports
// context.DeadlineExceeded once the clock reaches it. While clock.IsSystem reports the clock as
// the system clock, that context is the one context.WithTimeout returns. A test passes a
// clock.Clock it advances itself, so a deadline expires without waiting for it. A health.Health
// takes its own clock through health.WithClock, which sets the clock behind its uptime, each
// check's duration and the per-check timeout. The fake clock for such tests is clocktest.Manual, in
// go.vipengele.org/commons/clock/clocktest, whose AfterFunc runs a timer's callback inside the
// Advance call that reaches its deadline; go.vipengele.org/daemon/daemontest holds the other
// helpers.
//
// # Panics
//
// A panic in a Runner's Start, Stop or Err is recovered into a *PanicError and never re-raised. A
// panic in Start is always a start failure, and a panic in Stop a stop problem. The PanicPolicy,
// set with WithPanicPolicy, applies only to a running Runner that exits with a *PanicError: under
// PanicFail, the default, that exit is a failure that begins shutdown; under PanicIsolate it is
// recorded and the other Runners keep running.
//
// # Func
//
// Func adapts a function to a Runner. Start launches the function in a goroutine of its own and
// returns at once. The function gets a context carrying the values of the start context but not
// its cancellation, so it keeps running when the start phase ends; Stop cancels it. A function
// that returns ctx.Err() once stopped exits with context.Canceled, a clean stop. WithOrder places
// it in the start order. A nil function makes a Runner that exits at once with ErrNilFunc.
//
// # HTTP
//
// NewHTTPServer returns a Runner that binds an *http.Server's Addr in Start, so a failure to bind
// is a start failure; NewHTTPServerListener serves on a listener the caller has already bound.
// Both have Order DefaultHTTPOrder unless WithOrder places them, so the server starts after the
// Runners at the default Order and is stopped before them. Start sets the server's BaseContext to
// a context free of the start context's cancellation, cancelled only once the drain ends. Stop
// shuts the server down: requests in flight have the rest of the grace period to finish rather
// than having their contexts cancelled when shutdown begins, and the server is closed when the
// grace period ends first. The server's TLSConfig is the TLS switch: a server with one is served
// over TLS with the certificate it carries, one without it over plain HTTP. A TLSConfig that sets
// none of Certificates, GetCertificate and GetConfigForClient makes Start return ErrNoCertificate,
// a start failure. A nil server makes Start return ErrNilServer, and a nil listener
// ErrNilListener. A panic in the server exits the Runner with a *PanicError naming it. Binding,
// TLS, panic recovery and the drain are go.vipengele.org/httpserver's; the Runner adds the
// Supervisor contract. A server hardened for the Runner, with the middleware, authentication and
// TLS configuration a daemon needs, is built by httpserver.New.
//
// # Systemd
//
// WithSystemd has Run report to systemd through its notification protocol: READY=1 once every
// Start has returned, STOPPING=1 as the stop phase begins and, when the unit sets WatchdogSec=, a
// WATCHDOG=1 ping at READY=1 and then at half the interval for as long as the run is live; the
// half interval is the target the ticks are scheduled for, not a deadline: a tick, the Liveness
// snapshot plus the WATCHDOG=1 write, that runs past it starts the next tick as soon as it
// finishes, so its ping is late against that schedule by the overrun, and systemd restarts the
// process only when the time since the preceding accepted ping exceeds the whole interval. The
// write alone is bounded at the one second systemd.Notify puts on it. The function it takes reads
// the environment, so a test passes its own and no code reads os.Getenv. Outside systemd, and on
// any operating system but Linux, nothing is sent. A notification that fails is logged and never
// changes what Run returns. A Run that cannot take the WithInstanceLock lock, or whose
// WithUpdateGuard Boot fails or rolls back, sends neither READY=1 nor STOPPING=1. The unit side is service.WithSystemdNotify: a unit installed by daemon/service
// is Type=notify only with it, and systemd gives a unit of any other type no NOTIFY_SOCKET.
//
// Socket activation is go.vipengele.org/daemon/systemd: Listeners returns the sockets systemd
// opened, keyed by name, and one is passed to NewHTTPServerListener to serve on it. The sockets
// come from a .socket unit the user writes; this library generates none.
//
// # Windows service
//
// WithWindowsService has Run serve the run as a Windows service when the service control manager
// started the process, reporting start-pending, running and stop-pending to it; it does nothing
// elsewhere. It is the counterpart of WithSystemd, and the service side is a ScopeSystem service
// installed by daemon/service on Windows.
//
// # Update guard
//
// WithUpdateGuard has Run guard a self-update of the binary with an UpdateGuard, typically a
// *selfupdate.Machine of go.vipengele.org/daemon/selfupdate. Run calls its Boot once the instance
// lock, if any, is held and before the first Start. A Boot that cannot judge the boot fails the
// run closed: Run returns its error and starts no Runner. A Boot that rolls the update back makes
// Run return an error wrapping ErrRestartRequired, with no Runner started, so the process exits
// for the restored binary to be started; an error Boot reports beside the rollback is logged and
// left out of that error, which RestartRequested would otherwise not report as a restart. Run
// calls Confirm once, after the callback of WithReady, READY=1 and the running status of the
// Windows service control manager, so the update is confirmed only by a run that started, and
// neither notification waits for it. A Confirm that fails is logged and the run goes on.
//
// # Self-update
//
// A daemon that updates its own binary builds one go.vipengele.org/update Config with BackupGuard
// set to a *selfupdate.Machine, and shares it. The update command, daemoncmd.NewUpdate, installs
// a release, records it with Machine.Begin and restarts the service. A Runner that updates in
// process calls Machine.Apply and returns its error, which wraps ErrRestartRequired, so Run ends
// with a requested restart and the process exits 0 for its service supervisor to start the
// installed binary. The Supervisor, built with WithUpdateGuard(machine), has Boot judge each boot
// of the updated build, rolling it back when it is out of attempts, and Confirm the update once
// the run is up. The same Config goes to the pre-run hooks of Config.UpdateCheckHooks, so a
// stale-backup removal keeps the backup of a pending update. Example_selfUpdate in daemoncmd wires
// the Config, the command, the pre-run hooks and the Supervisor, with a Runner that returns an
// error of the shape Machine.Apply returns.
//
// # Supervisor detection
//
// UnderSupervisor reports whether the process was started as a service by systemd, launchd or the
// Windows service control manager. It matches exactly: SYSTEMD_EXEC_PID equal to the pid, the
// launchd label XPC_SERVICE_NAME equal to the service label, or a service control manager host.
// A process started from a terminal matches none of them. A check that cannot tell counts as not
// supervised, which only makes a caller show a warning it could have skipped.
//
// # Single instance
//
// The instance lock lets one instance of a tool run at a time for one runtime directory. A program
// that has no Supervisor takes it with AcquireInstance and releases it with Instance.Release; a
// program run by a Supervisor passes WithInstanceLock to New, and Run takes the lock before the
// first Start and releases it as Run returns, once every Runner has been stopped or, at the end of
// the grace period, abandoned. The lock is never released between two Stops, so no second instance
// starts while a Runner of the first is still stopping. While another instance holds it, Run
// starts no Runner and returns the *AlreadyRunningError.
//
// The lock file, instance.lock, lives in the runtime directory paths.Resolve gives the tool's
// identity, which is never XDG_RUNTIME_DIR: the system removes that directory when the user's
// last session ends, and a second instance would then lock a new file. The lock alone decides
// which instance runs. Beside it the holder records its pid in instance.holder, which only
// enriches the *AlreadyRunningError, matched with errors.Is against ErrAlreadyRunning; writing
// it is best effort. Its accepted failure modes follow from that: a loser may read a previous
// holder's pid while a new holder is rewriting the record, or a stale one on Windows, where a
// rename can fail while another process reads the file; a PID of 0 means the record could not be
// read; a crash leaves at most one stray instance.holder.tmp, which the next write replaces. A
// Runner abandoned at the end of the grace period may still be running when the lock is
// released.
//
// # Health
//
// The health model is package health of go.vipengele.org/httpserver: a health.Health, built with
// health.New, is a registry of health checks that runs them, concurrently and each under its own
// timeout, whenever a snapshot is asked for. A Liveness check says whether the process should be
// restarted, a Readiness check whether it should receive traffic, and its Handler answers /livez,
// /readyz and /status. The status command of package daemoncmd is a client of /status.
//
// WithHealth has New register the Supervisor's own checks in a health.Health with AddAll, as its
// last step and all or none, so a New that fails leaves the Health as it was. They are fed from
// state Run publishes at each step of the run:
//
//   - supervisor.live, a Liveness check, passes from the beginning of the start phase until Run
//     returns. A panic isolated under PanicIsolate does not fail it: isolation keeps the process
//     up.
//   - supervisor.ready, a Readiness check, passes once every Start has returned, while no Runner
//     has exited or been isolated and shutdown has not begun.
//   - Each Runner that is a HealthChecker gets a Readiness check named after it. The check calls
//     CheckHealth only while the Runner is running: its Start has returned nil, it has not exited
//     and shutdown has not begun. At any other time it fails without calling CheckHealth.
//
// A run is therefore down before Run and after it returns, unready while starting, while stopping
// and once a Runner's panic has been isolated, and ok in between. A reload round under WithReload
// changes none of the checks: the run stays ready while its Runners reload, and a Reload failure
// begins shutdown, which makes it unready as any failure does. A Runner name already held by
// the Health, including supervisor.live and supervisor.ready, makes New fail with an error that
// matches health.ErrDuplicateCheck.
//
// The systemd watchdog of WithSystemd asks the Health only for its Liveness checks, through
// SnapshotOf, so a Readiness check never holds a ping back.
//
// # Errors
//
// Run returns nil when its context is cancelled and every Runner stops cleanly. Otherwise it
// returns the errors joined with errors.Join, in this order: the failure that began shutdown
// (a start failure, ErrStartTimeout, ErrRunnerExited or a Runner's exit), the panic exits isolated
// under PanicIsolate in start order, then the stop problems in stop order. A Start error that only
// reports the end of its context once the start phase has ended is dropped, and so is an exit
// during shutdown whose Err wraps context.Canceled; any other exit during shutdown is a stop
// problem. With WithInstanceLock, a lock that cannot be taken is Run's only error, an
// *AlreadyRunningError while another instance holds it, and no Runner is started. A second Run
// returns ErrAlreadyRan, even after a first that returned because the lock was held or because
// the Windows service check failed: Run marks the Supervisor as run before anything else, so a
// program that retries builds a new Supervisor with New. Under WithWindowsService a second Run
// returns ErrAlreadyRan without going to the service control manager. A Reload that returns an error or panics is a failure of the Runner,
// naming it, and one that overruns the round's deadline is ErrReloadTimeout naming it; a deadline
// that passes between two Reloads is ErrReloadTimeout naming no Runner. Each begins shutdown and
// leads the joined errors as a start failure does. A rejected configuration is not an error. A
// failed systemd notification is logged, never returned. Under WithWindowsService, an error of the
// IsWindowsService check is returned wrapped as "daemon: windows service:" and no Runner is
// started; an error of the service control manager's dispatcher is wrapped the same way and joined
// after the run's error when the run took place, and alone when it did not; a dispatcher that
// returns without ever starting the service is an error saying so. Under WithUpdateGuard, a Boot
// that fails is Run's only error, wrapped as "daemon: update guard boot:", and a Boot that rolls
// the update back makes Run's only error one wrapping ErrRestartRequired; neither starts a Runner,
// and a Confirm that fails is logged, never returned. Match with errors.Is and errors.As.
//
// # Restart
//
// A Runner asks for the process to be restarted by exiting with an error wrapping
// ErrRestartRequired. RestartRequested reports whether every leaf of the error Run returned is
// such a restart; it is false when the restart is joined with any other problem or with a
// *PanicError or *host.PanicError. A consumer turns a requested restart into exit status 0, so a
// service manager that restarts the process does so without recording a failure:
//
//	err := sup.Run(ctx)
//	if daemon.RestartRequested(err) {
//		return nil
//	}
//	return err
//
// On Windows, under WithWindowsService, a clean exit would leave the service stopped, so Run
// reports a requested restart to the service control manager itself, as a stop with
// WindowsRestartExitCode, which the recovery action installed by go.vipengele.org/daemon/service
// relaunches. Every other ending the manager did not ask for reports WindowsFailureExitCode, and a
// Stop or Shutdown control of the manager exits 0 (ADR-0034, "On Windows a requested restart is a
// non-zero service exit"). The consumer's own exit status does not reach the manager.
//
// # Reload
//
// WithReload[T] makes Run reload its configuration when the process receives SIGHUP. A round loads
// the configuration once, with the function given to WithReload, even when no Runner implements
// Reloader[T]. It then offers the result, in start order and one at a time, to each running Runner
// that implements Reloader[T]; a Runner that has exited, one isolated under PanicIsolate and one
// that implements Reloader for another type are skipped. The load and every Reload of the round
// share one deadline: the start timeout, or the end of the context passed to Run.
//
// A configuration the load fails to produce, by an error, a panic or the deadline, is rejected:
// a Warn is logged, no Runner is called and every Runner keeps the configuration it has, and Run
// keeps running. A Reload that returns an error, panics or is still running at the deadline is a
// failure like a failed Start: the configuration is not rolled back, no later Runner is offered it
// and shutdown begins. A Reload that overran is ErrReloadTimeout naming the Runner; a deadline
// that passes between two Reloads is ErrReloadTimeout naming no Runner, and no later Runner is
// offered the configuration. The context passed to Run ending during a round is shutdown, not a
// failure.
//
// A Runner's Reload never runs at the same time as its Start, Stop or another Reload, except that a
// Reload abandoned at the deadline may still be running while Stop is called, as an abandoned Start
// can.
//
// SIGHUPs coalesce. One received during the start phase begins a round once Run starts waiting,
// any number received during a round begin one more round, and one received during shutdown is
// dropped.
//
// A program built on go.vipengele.org/cli/core, which this package does not import, passes a
// closure over its loader:
//
//	daemon.WithReload(func(ctx context.Context) (T, error) {
//		r, err := opts.Load(inv)
//		return r.Value(), err
//	})
//
// # Logging
//
// WithLogger sets the logger Run reports through. Without it Run's records go to logging.Default(),
// which writes through slog.Default() as it is when each record is written. Every record about a Runner names it under the attribute "runner", and each error Run
// returns is logged once, as it is found, under the attribute "err". The text of a Runner, Reload or
// update guard error logged there has the query values, fragment and userinfo password of every
// *url.Error in its chain stripped, so a credential an HTTP client puts in a URL stays out of the
// record; errors.Is and errors.As on the logged error still see the original chain. Any other
// credential in error text is the logger's Redaction to match. The Event an Observer is given
// carries the error unstripped.
//
// At Info, "runner started" is logged for a Runner whose Start returned nil and "runner stopped"
// for one whose Done closed in the stop phase without a problem. At Warn, "runner stop timed out"
// is logged for a Stop that returns an error and for a Stop or Runner still pending when the grace
// period ends. At Error, "runner panicked" is logged for a problem that carries a *PanicError, and
// otherwise "runner start failed", "runner exited" or "runner reload failed" for the event it
// belongs to. A panic exit isolated under PanicIsolate is logged when it happens.
//
// A reload round ends with one record, or none when the context passed to Run ends it:
// "reload rejected" at Warn, with no "runner"; "reload applied"
// at Info, with the names of the Runners whose Reload took the configuration under "runners"; or
// the Error record of the Reload failure that begins shutdown, naming its Runner. A deadline that
// passes between two Reloads is logged as a reload failure of the Runner whose Reload is not
// called, though the error Run returns names no Runner.
//
// The error of a load may quote a configuration value, a secret included, so "reload rejected"
// carries neither it nor its text, nor the value of a panic. It says why under "cause":
//
//   - "timeout" for a load that overran the deadline of the round;
//   - "panic" for one that panicked, with the type of the panic value under "panic_type";
//   - "error" for one that returned an error, with the type of the first error in its chain that is
//     not a generic wrapper under "error_type".
//
// An *fs.PathError a load returned adds its operation and path under "op" and "path" and the
// system's error under "errno". A *config.FieldError adds the "key" and "origin" that
// host.FieldErrorAttrs returns for it, and leaves out a path, which can be the value of the key. A
// load that opens a file its configuration names has that path logged when it returns the
// *fs.PathError outside a *config.FieldError. The error itself is the Err of the EventReloadRejected
// an Observer gets.
//
// # Signals
//
// The package never subscribes to SIGINT or SIGTERM: a program that stops on them cancels the
// context passed to Run from its own signal handler, or calls UseSignals of its Host. With
// WithReload, and only then, Run takes SIGHUP, from once the instance lock is held until Run
// returns after the stop phase, so a SIGHUP during start or shutdown never ends the process. On
// Windows the option is accepted and a reload never fires. Under WithWindowsService, the Stop and
// Shutdown controls of the service control manager take the place of a signal: each cancels the
// context the run uses, and the package still handles only SIGHUP, under WithReload or UseReload.
//
// # Running in a container
//
// In a container the container runtime supervises the process, so the daemon runs as the image's
// entrypoint and no service manager is involved. A multi-stage build keeps the toolchain out of
// the image. MYTOOL stands for the tool's EnvPrefix:
//
//	FROM golang:1.27 AS build
//	WORKDIR /src
//	COPY . .
//	RUN CGO_ENABLED=0 go build -o /out/mytool ./cmd/mytool
//
//	FROM debian:bookworm-slim
//	RUN groupadd --gid 10001 mytool \
//	 && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /var/lib/mytool mytool \
//	 && mkdir -p /var/lib/mytool \
//	 && chown 10001:10001 /var/lib/mytool
//	COPY --from=build /out/mytool /usr/local/bin/mytool
//	ENV MYTOOL_HOME=/var/lib/mytool
//	ENV MYTOOL_CONTAINER=1
//	VOLUME /var/lib/mytool
//	USER 10001:10001
//	ENTRYPOINT ["/usr/local/bin/mytool", "--log-format", "json", "serve"]
//
// The user and group have the pinned id 10001, so a named volume keeps its ownership when the
// image is rebuilt. MYTOOL_HOME, the variable paths.Resolve reads for the tool's directories,
// points at the volume that holds the state, the instance lock included. MYTOOL_CONTAINER=1
// states that the process runs in a container rather than leaving it to detection, which reads
// Linux container markers only; any set value other than a false one (0, false) forces it on.
//
// The exec form of ENTRYPOINT makes the daemon PID 1, and no init process is needed: the daemon
// spawns no child processes, so none is left unreaped. PID 1 has no default action for SIGTERM,
// which is how a container is asked to stop. A program built on go.vipengele.org/cli/core
// already cancels the context passed to Run on SIGINT and SIGTERM. A program that calls Run
// itself cancels that context, for example with signal.NotifyContext, or SIGTERM is ignored and
// the runtime kills the process when its stop timeout ends.
//
// The restart policy is always or unless-stopped (docker run --restart unless-stopped, Compose
// restart: unless-stopped, or a Kubernetes Deployment), never on-failure: a requested restart
// exits with status 0, which on-failure does not restart. Logs go to stderr, which the runtime
// collects, as JSON under --log-format json; stdout is left to data.
//
// Package service refuses in a container: New returns a *ContainerError matching ErrContainer,
// which says to run the process as the entrypoint. A tool that updates itself tells the user to
// pull a newer image in place of installing the release.
package daemon
