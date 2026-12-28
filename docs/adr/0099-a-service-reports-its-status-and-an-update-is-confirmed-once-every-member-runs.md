# A service reports its status, and an update is confirmed once every member runs

Status: accepted. It amends `0065-a-host-runs-hosted-services-and-tasks-and-a-daemon-is-a-group-of-them.md`
(what a service says of itself), `0025-health-is-checked-on-demand-with-distinct-liveness-and-readiness.md`
(when `supervisor.ready` passes) and
`0033-a-daemon-self-update-restores-the-binary-before-recording-the-rollback.md` (when an update is
confirmed and which boots count).

A self-update that does not work is rolled back only while it is pending, so confirming it needs to know
that the new build works. Only the service knows that. A service whose work is a function looked started as
soon as the function was launched, so a build that failed a moment later was confirmed, its backup was
deleted, and it could never be rolled back. The framework cannot infer the answer from outside: a build
that cannot reach its database looks the same whether the database is down or the build has the address
wrong.

So the service states its status, the Host keeps the latest one, and anything can read it.

## The rule

- **A service reports.** `host.NewService` gives its function a `report`, which takes `Waiting(reason)` or
  `Running()`. The parameter is mandatory, so no service is written without the question being answered.
  Its `Start` returns at the first report. A function that ends before it is a failed start with that error,
  and one that never reports fails the start timeout by name.
- **Waiting is for something outside the build**, such as a database that is down. It releases the start:
  the later members start, the health routes that tell of the wait among them, `EventReady` comes and
  systemd gets `READY=1`. Nothing limits it. A service that should give up returns an error.
- **The Host sets the rest.** `starting`, `completed` and `failed` are not a service's to report. A Task is
  running once launched, and a member that reports nothing is running once its `Start` returned nil.
  `Host.Status` returns the latest of every member, and the Observers get each change.
- **An update is confirmed once `EventReady` has come and every member is running or completed**, never
  after a member failed and never when the stop came first.
- **A stop during a wait is no boot attempt.** When the Host stops for no failure while a member waits and
  none has failed, the attempt counted for that boot is taken back, under the instance lock. Otherwise an
  operator restarting a daemon during an outage would roll a good build back. A member that ends for a
  restart (`daemon.ErrRestartRequired`) has not failed.
- **Readiness fails while a member waits**, with its reason. Liveness does not: a restart does not bring the
  database back.

## Considered options

- **Confirming after a fixed time.** Any length is wrong for some service: a failure that comes later is
  confirmed, and a short outage that lasts longer than the time is not told from a broken build.
- **Readiness as the signal.** It answers whether traffic should come now, and depends on what the
  daemon talks to. An outage would use up the boot attempts of a good build.
- **Liveness as the signal.** It says the process need not be restarted, which is true from the first
  moment, before any work has been tried.
- **A callback that only says started.** It is one answer to two questions. A service that waits for its
  database either calls it, and a build that has proved nothing is confirmed, or does not, and the start
  times out and the outage counts as a failed attempt.
- **Pausing the start timeout, or extending systemd's, while a service waits.** The later members, the
  health routes among them, would not start, so nothing would tell why the daemon is stuck.
- **A limit on the wait.** Only the author of the service knows how long its dependency may be away.

## Consequences

- Breaking at `v0` for every caller of `host.NewService`; a service with nothing to prepare reports
  `Running()` first. `daemon.UpdateGuard` gains `UncountBoot`.
- A failure after `Running` and the confirmation is an ordinary crash and rolls nothing back. A service
  reports `Running` once its work has succeeded, not once it is about to be tried.
- A process killed, or a machine that loses power, during a wait still counts a boot attempt.
- Under `PanicIsolate`, a member that panicked before the update was confirmed leaves it pending for as
  long as the process runs, and that boot counts.
- A build that waits for ever for what never comes, such as a database at an address it has wrong, stays
  pending and is not rolled back. Its service tells the two apart, or gives up after a time of its own.
- A pending update refuses every other one, so while a build waits no release is installed over it, the
  one that would mend it included. Restarting it does not help, since a stop during a wait is no attempt.
  The way out is the `update-rollback` command
  (`0100-the-update-command-follows-the-update-and-restores-what-the-service-cannot.md`), or
  `selfupdate.Machine.MarkFailed` called by the waiting build; both put the previous binary back.
