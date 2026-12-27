// Package selfupdate tracks a daemon's update of its own binary, so that an update the new build
// cannot confirm is rolled back, whichever process notices.
//
// An update moves through four statuses, kept in a Record in a Store: idle, with no update in
// progress; pending, once the new binary is installed and its backup kept; confirmed, once the
// updated build has proved itself and the backup is released; and rolled_back, once the backup is
// restored. The steps run in different processes (the one that installs, each boot of the new
// build, a guard that judges it), so the Store changes the Record only under a lock.
//
// Each boot of the updated build while the update is pending is counted in the Record before the
// build is judged, so a build that crashes before it can confirm still uses up its attempts. A boot
// that is stopped while the build waits for something outside it is taken back by Machine.UncountBoot,
// which daemon.UseUpdateGuard calls, so an outage does not roll a good build back. A process that is
// killed takes nothing back. A
// rollback restores the backup binary over the target before it records rolled_back: a record
// never says rolled back while the new binary is still in place. A service that may not write in the
// directory of the binary cannot make that restore. It sets Record.RestoreNeeded, and another process,
// such as the update command root runs, calls Machine.Restore with the paths it knows itself.
//
// Machine.Apply installs a release through go.vipengele.org/update and writes the Record pending
// before the executable is swapped: Machine.Begin runs from an update.BeforeInstall hook of
// update.Config.Apply, once the staged binary has passed every check and before Install renames
// anything, and the Service's update check installs through Machine.Apply too. A crash between the
// record and the swap leaves a pending update whose binary never started, which the next Boot judges
// and rolls back. When Begin refuses, with ErrUpdatePending while another update is pending, nothing
// is installed. When the install fails after Begin and the executable is as it was,
// Machine.Abandon records the update rolled_back at once, so a later attempt may retry. It refuses a
// record that is not pending with ErrNoPendingUpdate and an update pending for the running version
// with ErrUpdateRunning, since the swap happened and Boot judges it. When the executable may hold no
// binary (an *update.RestoreError), the record stays pending for Boot.
//
// Machine.Apply gives the Config a BackupGuard of its own call, which answers as the Machine, so no
// update starts while another is pending, until that call's Begin has succeeded, and from then on
// does not count the pending record the call began, so its own install is not refused. Every other
// Config carrying the Machine stays refused while the update is pending. On success Machine.Apply
// runs the post-update hooks, keeps the backup update made, and returns an error wrapping
// daemon.ErrRestartRequired. A member of a Host that exits with it ends host.Host.Run with a restart,
// and the service supervisor starts the installed binary, whose boots Boot judges. A version is
// compared with a leading "v" ignored, so a build reporting "1.2.3" is the release tagged "v1.2.3".
//
// NewService returns the Service that schedules the checks and applies updates, a host.Service that
// implements daemon.Reloader[T]. A daemon adds it to its Host beside daemon.UseUpdateGuard, which has
// the Machine judge each boot and confirm the update once every member runs, and daemon.UseReload, so a SIGHUP loads the
// configuration and the Service takes its Settings from it through the settingsOf function:
//
//	updates, err := selfupdate.NewService(cfg, machine, selfupdate.DefaultSettings(),
//		func(c Config) selfupdate.Settings { return c.Update })
//	daemon.UseInstanceLock(h, id, paths.Options{})
//	daemon.UseUpdateGuard(h, machine)
//	daemon.UseReload(h, loadConfig)
//	h.Add(updates)
//
// Settings holds two configuration keys: interval, the time between checks, which is
// DefaultInterval (24h) when zero and at least MinInterval (1h) otherwise; and auto_apply, which
// makes a check install the release it finds rather than only report it. DefaultSettings sets the
// default interval and auto_apply on. The first check waits for a jitter, a hash of the binary's
// path modulo a tenth of the interval, so daemons at different paths do not all ask the release
// server at once. On Windows there is no SIGHUP, so a change to interval or auto_apply does not
// reload there; it takes effect at the next start.
//
// A release that Boot or MarkFailed settled as rolled back is installed again by a check, since it may
// have failed for a temporary reason, but only after a wait that grows with each such failed round of
// the same version, counted in the Record: 1, 2, 4 and then 7 days, however many follow. A build that
// stops before it calls Boot is never rolled back by itself; once the previous binary is put back by
// hand, its Boot counts the round. So does the Boot after a process that stopped between the pending
// Record and the swap, which looks the same. Another release does not wait, nor does an operator's own
// Machine.Apply or update command, and the Record of another version replaces the count. A recorded
// rollback further ahead of the clock than the wait itself is not waited on, and one recorded with the
// clock behind waits less. An install that fails and is abandoned adds no round, but restarts the wait
// of the rounds before it; one that fails before its update is recorded pending changes no Record.
//
// The Machine is the update.BackupGuard of the binary: every update.Config the consumer uses for it,
// such as the one behind its update command and its update check hooks, must carry the Machine as
// its BackupGuard, or the check hook on Windows removes the backup of an update awaiting
// confirmation (ADR-0033). NewService refuses a cfg whose BackupGuard is another value.
//
// A check that installs an update ends the Service with an error matching daemon.ErrRestartRequired,
// for which daemon.RestartRequested reports a restart of what host.Host.Run returns. The old binary's backup is kept for the
// Machine's rollback, so the caller never calls Installed.Discard: that would remove the backup a
// failed boot of the new build restores.
//
// # Under systemd
//
// A system service installed through go.vipengele.org/daemon/service that updates itself needs three
// settings, which the systemService example shows together:
//
//   - service.WithSelfUpdate. The unit's sandbox makes /usr and the home directories read-only, and
//     the option keeps the directory of the binary writable. Without it, an update there fails with an
//     *update.PermissionError. A Boot cannot restore the backup either, which is a *RestoreError and
//     leaves the update pending with RestoreNeeded set, and Confirm cannot remove it, which is a *BackupRemovalError.
//   - A binary in a directory of its own, such as /opt/mytool, and not in /usr/local/bin: the option
//     makes the whole directory writable to the service.
//   - A state directory the service can resolve and write to: update.Config.StateDir, for example below
//     /var/lib/mytool, or the <PREFIX>_HOME variable in service.Config.Env, which moves every directory
//     paths.Resolve gives, that of the instance lock included. With neither, the directory is below the
//     home directory. systemd sets no HOME for a system service without a User, so resolving the
//     update.Config fails; with a User whose home is below /home, the default hardening makes it
//     read-only, so the state cannot be written. Under ProtectSystem=strict the directory also goes in
//     Hardening.ReadWritePaths, and has to be created before the service is installed: systemd starts no
//     unit that lists a directory there which does not exist.
//
// A service that is already installed gets the new unit when it is installed again.
//
// The option gives no file permission, so a service with an unprivileged User cannot replace a binary
// in a directory of root's. Do not give its account write access there while root runs that binary, be
// it to install or to update the service: whoever can replace the binary has its own code run as root.
// Update such a service with a command root runs, as daemoncmd.NewUpdate describes; the command also
// restores the previous binary when the update fails.
//
// # Record and report
//
// FileStore is the Store over one JSON file. It creates no directory, and a missing file is idle.
// A corrupt file is an error rather than idle, so that a pending update is never forgotten; an
// operator clears it by deleting the file.
//
// Reporter reports the recorded update as a health.UpdateStatus for the daemon's health snapshot.
// It only reads the Store: a missing record is idle, and a record that cannot be read is unknown
// with the cause in Error, never idle. The consumer supplies the release channel and watermark as
// plain strings, so the package knows nothing of where releases come from.
package selfupdate
