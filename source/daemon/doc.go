// Package daemon makes a program run by a host.Host of go.vipengele.org/host a daemon: it adds
// what a long-running process needs from the operating system, and keeps a second instance of the
// same tool from running beside it. Its subpackage daemoncmd holds the commands a tool built on
// cli/spec uses to manage its daemon.
//
// A daemon is a Group of members, the units of its long-running work, on a Host. The package of the
// Host documents how members are started and stopped, the start timeout and the grace period, the
// clock, panics and the panic policy, the Observers and the execution context. An HTTP server is a
// member through go.vipengele.org/httpserver. A member is no operation: it starts a unit of work,
// with execctx.NewUnitOfWork, for each operation it performs.
//
// # Companions
//
// A daemon adds each companion it needs with one call before Run:
//
//	h, err := host.New()
//	if err != nil {
//		return err
//	}
//	daemon.UseWindowsService(h)
//	daemon.UseInstanceLock(h, identity, paths.Options{})
//	host.UseSignals(h)
//	daemon.UseReload(h, load)
//	daemon.UseLifecycleLog(h)
//	daemon.UseUpdateGuard(h, machine)
//	daemon.UseHealth(h, registry)
//	daemon.UseSystemd(h)
//	h.Add(host.NewGroup("daemon", members...))
//	err = h.Run(ctx)
//	if daemon.RestartRequested(err) {
//		return nil
//	}
//	return err
//
// The companions start in this order, and stop in the reverse of it:
//
//   - "windows-service", of UseWindowsService, and "instance-lock", of UseInstanceLock. Both have
//     host.OrderFirst, so they start in the order added: UseWindowsService is called first.
//   - "reload" and "reload-halt", of UseReload, and "lifecycle-log", of UseLifecycleLog.
//   - "update-guard", of UseUpdateGuard, whose Boot runs before any other member starts.
//   - "health", of UseHealth.
//   - "systemd", of UseSystemd.
//   - The members of the daemon, which have their own Order.
//   - "update-confirm", of UseUpdateGuard, whose Confirm runs once the Host is ready and every member
//     runs.
//
// Companions of one line start in the order added, which matters only for the first: the others may
// be called in any order. Each Use function documents its companion. None keeps the Host running: a
// Host with nothing else left stops.
//
// What the companions do reaches every member of the Host, those of its Groups included: a member
// may be a Reloader, which UseReload offers a new configuration, or a HealthChecker, which
// UseHealth checks, and asks for a restart with ErrRestartRequired.
//
// # Errors
//
// Host.Run documents what it returns and how it joins it. To those outcomes a daemon adds:
//
//   - A lock that cannot be taken is a start failure, an *AlreadyRunningError while another instance
//     holds it, which errors.Is matches with ErrAlreadyRunning.
//   - A Reload that returns an error is a failure that stops the Host, naming the member. One that
//     panics is a *host.PanicError naming the member, under either panic policy. One that overruns
//     the deadline of its round is ErrReloadTimeout naming the member; a deadline that passes between
//     two Reloads is ErrReloadTimeout naming none. A rejected configuration is not an error.
//   - A Boot of the update guard that fails is a start failure. A Boot that rolls the update back
//     makes Run return an error wrapping ErrRestartRequired. A Confirm that fails or panics is logged,
//     never returned, as is an UncountBoot.
//   - A failed systemd notification is logged, never returned.
//   - Under UseWindowsService, an error finding out whether the SCM started the process, or
//     connecting to it, is a start failure, and losing the connection later is a failure of the
//     member "windows-service".
//   - A Health that rejects a check of UseHealth is a failure of the member "health".
//
// Match with errors.Is and errors.As.
//
// # Logging
//
// The companions log through h.Logger. A Host writes no record about its members by itself:
// UseLifecycleLog does, and lists its records. Each record about a member names it under "member".
//
// A reload round ends with one record, or none when a stop of the Host ends it: "reload rejected" at
// Warn, with no "member"; "reload applied" at Info, with the names of the members whose Reload took
// the configuration under "members"; or, at Error, "member reload failed", or "member panicked" for a
// Reload that panicked, naming the member. A deadline that passes between two Reloads is logged as
// a reload failure of the member whose Reload is not called, though the error Run returns names
// none. "reload waits until the host is ready", at Warn, is for a SIGHUP received before then.
//
// The update guard logs "update rollback not recorded" at Warn, for a rollback that could not be
// recorded, "update confirmed, backup not removed" at Warn, for an update that is confirmed all the
// same, "update confirm failed" and "update boot attempt not taken back" at Error, and "member
// panicked" at Error, under the member "update-confirm" for a Confirm that panicked and "update-guard"
// for an UncountBoot. UseSystemd logs "systemd notify failed", with the
// state not sent under "state", and "systemd watchdog disabled", both at Warn.
//
// A member, Reload or update guard error is logged under "err" as it is, so a URL in it is written
// whole: the logger's Redaction decides what is redacted from a record.
//
// The error of a load may quote a configuration value, a secret included, so "reload rejected"
// carries neither it nor its text, nor the value of a panic. It says why under "cause":
//
//   - "timeout" for a load that overran the deadline of the round;
//   - "panic" for one that panicked, with the type of the panic value under "panic_type";
//   - "error" for one that returned an error, with the type of the first error in its chain that is
//     not a generic wrapper under "error_type".
//
// An *fs.PathError a load returned adds its operation under "op" and the system's error under
// "errno", and not its path, which can be a configuration value: that of a file the configuration
// names. A *config.FieldError adds the "key" and "origin" that host.FieldErrorAttrs returns for it.
// The error itself is the Err of the host.EventReloadRejected an Observer gets.
//
// # Signals
//
// The companions never subscribe to SIGINT or SIGTERM: a program that stops on them calls
// host.UseSignals, or cancels the context passed to Run from its own signal handler. UseReload, and
// only it, takes SIGHUP, from once the instance lock is held until the other members have stopped,
// so a SIGHUP during shutdown never ends the process; see UseReload for those received before the
// Host is ready. On Windows a reload never fires. Under UseWindowsService, the Stop and Shutdown
// controls of the SCM take the place of a signal, and stop the Host without a failure.
//
// A program built on go.vipengele.org/cli/core, which this package does not import, gives UseReload
// a closure over its loader:
//
//	daemon.UseReload(h, func(ctx context.Context) (T, error) {
//		r, err := opts.Load(inv)
//		return r.Value(), err
//	})
//
// # Restart and rollback
//
// A member asks for the process to be restarted by exiting with an error wrapping
// ErrRestartRequired. RestartRequested reports whether every leaf of the error Run returned is such a
// restart; it is false when the restart is joined with any other problem or with a
// *host.PanicError. A consumer turns a requested restart into exit status 0, so a service manager
// that restarts the process does so without recording a failure:
//
//	err = h.Run(ctx)
//	if daemon.RestartRequested(err) {
//		return nil
//	}
//	return err
//
// On Windows a clean exit would leave the service stopped, so under UseWindowsService the SCM is
// told of a requested restart as a stop with WindowsRestartExitCode, which the recovery action
// installed by go.vipengele.org/daemon/service relaunches. Every other ending the SCM did not ask
// for reports WindowsFailureExitCode, and a Stop or Shutdown control exits 0 (ADR-0034, "On Windows a
// requested restart is a non-zero service exit"). The consumer's own exit status does not reach the
// SCM.
//
// A daemon that updates its own binary builds one go.vipengele.org/update Config with BackupGuard
// set to a *selfupdate.Machine, and shares it. The update command, daemoncmd.NewUpdate, installs a
// release, records it with Machine.Begin, restarts the service and waits for the outcome, putting the
// previous binary back where the service may not. A member that updates in process
// calls Machine.Apply and returns its error, which wraps ErrRestartRequired, so the process exits 0
// for its service supervisor to start the installed binary. UseUpdateGuard(h, machine) has Boot
// judge each boot of the updated build, rolling it back when it is out of attempts, and Confirm the
// update once the Host is ready and every member runs or has completed. The attempts are counted across
// boots: a build that never gets there is restarted by the service supervisor until a Boot rolls it
// back, and that Boot asks for one more restart, into the restored binary.
//
// So what a member reports decides what becomes of an update (ADR-0099):
//
//   - host.Running() says the build works. A member reports it once its work has succeeded: a failure
//     after the update was confirmed is an ordinary crash and rolls nothing back.
//   - host.Waiting(reason) says that something outside the build is missing, such as a database that is
//     down. The update stays pending, supervisor.ready fails with the reason, and a stop of the daemon
//     meanwhile uses up no attempt, but for a process that is killed or loses power. Nothing limits the
//     wait, so a build that waits for what never comes, such as a database at a wrong address, is
//     neither confirmed nor rolled back. No other release is installed over it meanwhile, by a check
//     or by the update command, and a restart changes nothing. An operator puts the previous binary
//     back with the update-rollback command of daemoncmd.NewUpdate, and the build itself with
//     Machine.MarkFailed.
//   - An error returned before host.Running() is a failed attempt. A member returns one for what the
//     build itself has wrong, and to give up waiting.
//
// Under host.PanicIsolate, a member that panicked before the update was confirmed leaves it pending.
// The same Config goes to the pre-run hooks of
// Config.UpdateCheckHooks, so a stale-backup removal keeps the backup of a pending update.
// Example_selfUpdate in daemoncmd wires the Config, the command, the pre-run hooks and the Host.
//
// # Systemd
//
// UseSystemd reports to systemd through its notification protocol: READY=1, STOPPING=1 and, when the
// unit sets WatchdogSec=, WATCHDOG=1 pings at half its interval. Half the interval is the target the
// pings are scheduled for, not a deadline: a Liveness snapshot that runs past it makes its ping late
// by the overrun, and systemd restarts the process only when the time since the preceding accepted
// ping exceeds the whole interval. The unit side is service.WithSystemdNotify: a unit installed by
// daemon/service is Type=notify only with it, and systemd gives a unit of any other type no
// NOTIFY_SOCKET.
//
// Socket activation is go.vipengele.org/daemon/systemd: Listeners returns the sockets systemd
// opened, keyed by name, and one is passed to httpserver.NewListenerService to serve on it. The
// sockets come from a .socket unit the user writes; this library generates none.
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
// that has no host.Host takes it with AcquireInstance and releases it with Instance.Release; a
// daemon calls UseInstanceLock, which holds the lock from before its members start until they have
// all been stopped or, at the end of the grace period, abandoned. The lock is never released
// between two Stops, so no second instance starts while a member of the first is still stopping.
// While another instance holds it, no member starts and Run returns the *AlreadyRunningError.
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
// member abandoned at the end of the grace period may still be running when the lock is
// released.
//
// # Health
//
// The health model is package health of go.vipengele.org/httpserver: a health.Health, built with
// health.New, is a registry of health checks that runs them, concurrently and each under its own
// timeout, whenever a snapshot is asked for. A Liveness check says whether the process should be
// restarted, a Readiness check whether it should receive traffic, and its Handler answers /livez,
// /readyz and /status. The status command of package daemoncmd is a client of /status. UseHealth
// registers the checks of the daemon and of its members in it. The systemd watchdog of UseSystemd
// asks only for its Liveness checks, so a Readiness check never holds a ping back.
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
// already cancels the context passed to Run on SIGINT and SIGTERM. Any other program calls
// host.UseSignals, or SIGTERM is ignored and the runtime kills the process when its stop timeout
// ends.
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
