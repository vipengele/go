# The update command follows the update and restores what the service cannot

Status: accepted. It amends
`0033-a-daemon-self-update-restores-the-binary-before-recording-the-rollback.md` (who performs a
rollback) and `0099-a-service-reports-its-status-and-an-update-is-confirmed-once-every-member-runs.md`
(the way out of a wait that never ends). The backup is the one
`0022-install-replaces-the-executable-with-two-renames-and-keeps-a-backup.md` keeps.

A service rolls a failed update back by renaming the backup over its binary, which needs write access to
the directory of the binary. A system service that runs as an unprivileged account has none, and must not
have it while root installs its updates: whoever can replace the binary has its own code run as root. So
root installs an update that the service cannot undo, and a build that keeps failing stays down until
somebody moves the file.

## Decisions

- **The service says that it needs a restore.** It judges its own update as before and rolls back by
  itself wherever it can. When the restore is refused for a missing right or a read-only file system, the
  record says so in `RestoreNeeded` and `Reason`. The update stays pending, so its backup is kept and
  the next start tries again.
- **The update command stays until the outcome is known**, for every service it restarts, whatever
  account runs it, so nothing guesses who is able to restore. It restores the backup when the record
  asks for it, and when the time limit passes and the service does not run, which covers a build that
  crashes before it can record anything. Before the limit it does not act on a failed state, which a
  crashing service passes through between two starts.
- **A service somebody stops during the wait counts as one that does not run**, so its update is restored
  and it is started. One reading of the state cannot tell that stop from a restart that ended halfway or
  a broken build on its way down, and leaving either alone would leave the service down or crashing.
- **A running service that has not confirmed by then is left alone.** It may wait for a database, and
  ADR-0099 sets no limit on that. The command succeeds with a warning, and the update stays pending.
- **`update-rollback` restores a pending update on an operator's word**, from any build of the tool. It is
  the way out of a wait that never ends.
- **Root takes only the outcome from the record, never a path.** The record belongs to the service's
  account, which can write anything in it. The update command restores the paths of its own install.
  `update-rollback` resolves the service's binary, adds `.old`, and refuses a record that names other
  paths. What the account can cause is that root puts the previous binary of its own service back. That
  includes an update confirmed after the command ended, while its backup is still there: the account can
  mark it pending again, and an operator who then runs `update-rollback` brings the older build back. Every
  read of the record is limited in time and in size, so neither a pipe nor a file without end in its
  place holds up a command or fills its memory.
- **The restore comes before the record**, as in ADR-0033, with the service stopped and under the lock of
  the record. When the record cannot be written afterwards, the first boot of the restored build settles
  it.

## Considered options

- **A root step before every start of the service**, such as systemd's `ExecStartPre=+`. It runs code as
  root at each start of a service meant to be unprivileged, on the word of a record that account can
  write, and it exists only under systemd.
- **No automatic restore in this setup**, with a refusal or a warning before the install. The rollback is
  then missing where a person is least likely to watch, and a healthy release needs none of it.
- **Write access to the directory of the binary for the service's account.** The account could replace
  the binary that root runs.
- **Restoring as soon as the service is failed.** The service manager starts it again a few seconds later,
  and the boots that would confirm the build or count against it never happen.
- **A limit after which a waiting build is rolled back.** An outage longer than the limit would undo a
  good release.

## Consequences

- Breaking at `v0`: `daemoncmd.UpdateConfig.ConfirmTimeout`, two minutes by default, replaces
  `StartTimeout`, and `daemoncmd.NewUpdate` returns two commands. A healthy update returns once it is
  confirmed, not once the process is up.
- Nothing restores the backup once the command has ended. A build that starts to fail after that, or an
  update installed over a stopped service, needs `update-rollback` when the service cannot restore by
  itself.
- A service that confirms after the command has ended may be unable to remove its backup. The backup then
  stays until the next update replaces it, and the daemon logs that the update is confirmed.
- A service that crashes slowly can be caught running at the time limit. Its update then stays pending, as
  if it waited, and its own boots or `update-rollback` settle it.
