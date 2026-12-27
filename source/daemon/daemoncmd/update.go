package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/clock"
	"go.vipengele.org/daemon/selfupdate"
	"go.vipengele.org/daemon/service"
	"go.vipengele.org/update"
	"go.vipengele.org/update/updatecmd"
)

// DefaultConfirmTimeout is how long the update command waits for a restarted service to confirm the
// update when [UpdateConfig.ConfirmTimeout] is not set.
const DefaultConfirmTimeout = 2 * time.Minute

// pollInterval is how often the update command reads the record of the update.
const pollInterval = 500 * time.Millisecond

// rollbackName is the name of the command that rolls a pending update back.
const rollbackName = "update-rollback"

// backupSuffix names the backup of a binary, <binary>.old, as [update.Installed.Backup] does.
const backupSuffix = ".old"

// UpdateConfig is what [NewUpdate] builds the update command of a daemon from.
type UpdateConfig struct {
	// Update describes the tool and where its releases come from, as for
	// [updatecmd.Commands]. Its BackupGuard is replaced by Machine.
	Update update.Config
	// Machine records each installed update as pending, so the daemon's next boots judge and
	// confirm it, and guards the backup of a pending update. It is required.
	Machine *selfupdate.Machine
	// Manager returns the service manager that runs the daemon, called once per installed
	// update. It is required.
	Manager ManagerFunc
	// ServiceBinary is the path the service is installed to run. The update command restarts the
	// service only when it resolves, symbolic links followed, to the installed binary, and
	// update-rollback puts the previous binary back at the path it resolves to.
	ServiceBinary string
	// ConfirmTimeout bounds how long the update command waits for a restarted service to confirm the
	// update, from the end of the restart. It also bounds, one by one, the restart and every other step
	// that reads the record or asks something of the service manager. Zero or less is
	// [DefaultConfirmTimeout].
	ConfirmTimeout time.Duration
	// Clock times those waits. Nil is clock.System().
	Clock clock.Clock
}

// NewUpdate returns the commands that update a daemon: "update", which is [updatecmd.Commands] for
// cfg.Update with cfg.Machine as its [update.BackupGuard], so an update is refused with
// [update.ErrBackupInUse] before any download while an earlier one is pending, and "update-rollback",
// which puts the previous binary of a pending update back. It panics when cfg.Machine or cfg.Manager
// is nil.
//
// Once a release is installed and the Config's post-update hooks have run, update records it with
// [selfupdate.Machine.Begin], from the running version to the installed one, with the installed path
// and its backup, which it keeps for a rollback. When Begin fails, it rolls the install back and
// fails; when the rollback fails too, the error names both failures and the backup the previous
// binary stays at. A Begin that ran out of time may still be stored, so the command settles that record
// with [selfupdate.Machine.Abandon].
//
// The command then brings the service onto the new binary. When the installed binary is not
// [UpdateConfig.ServiceBinary], both resolved with their symbolic links followed, or the service
// manager reports [service.ErrNotInstalled], [service.ErrContainer] or [service.ErrUnsupported],
// or the service is not installed, the command says no service manager runs the binary and
// succeeds. Otherwise it acts on the state the service manager reports:
//
//   - running: it restarts the service and follows the update, as below.
//   - stopped: it says the service runs the new version when next started.
//   - starting: it says the next launch runs the new binary.
//   - failed: it says the service must be started by hand.
//   - unknown, or a state the manager cannot read: it warns that the service is to be restarted
//     by hand.
//
// Only a running service is restarted: in every other state the command calls neither Start nor
// Restart, and succeeds.
//
// # Following the update
//
// The daemon judges its own update: [selfupdate.Machine.Boot] rolls it back and
// [selfupdate.Machine.Confirm] confirms it, through daemon.UseUpdateGuard. The command reads the
// record every 500ms until the outcome is known, for at most [UpdateConfig.ConfirmTimeout]:
//
//   - confirmed: it removes the backup when the service has not, and succeeds.
//   - rolled back by the service: it fails and says why.
//   - pending, and the service may not put the previous binary back
//     ([selfupdate.Record.RestoreNeeded]): it stops the service, puts the previous binary back with
//     [selfupdate.Machine.Restore], starts the service and fails with the reason.
//   - still pending at the end of the wait, and the service does not run, as with a build that
//     crashes before it can record anything: the same. A service that fails before then is left to its
//     service manager, which starts it again. A service somebody stops during the wait looks the
//     same, so its update is restored and it is started: stop it once the command has ended.
//   - still pending at the end of the wait, and the service runs, as while it waits for a database:
//     it warns that the update is not confirmed and names update-rollback, and succeeds. The update
//     and its backup stay as they are, for the service to settle.
//
// An interrupted wait also leaves the update pending, and fails. So do a wait that ends with the state
// of the service unknown, one that ends with a record that cannot be read while the service runs, and a
// restart the command has no privileges for. Any other restart that fails is followed like one that did
// not, since a service manager may report the first failed start of a build that comes up at the next;
// when the service runs at the end without a confirmation, the command fails with the error of the
// restart.
//
// A service that confirms after the command has stopped waiting removes the backup itself. When its
// account may not, the backup stays until the next update replaces it, and the daemon logs that the
// update is confirmed and the backup was not removed.
//
// # update-rollback
//
// update-rollback does the same stop, restore, record and start for an update that is still pending,
// such as one whose build waits for something that never comes. It refuses when none is
// ([selfupdate.ErrNoPendingUpdate]), and needs the privileges to control the service. Any build of the
// tool can run it, the one it removes included. It puts <ServiceBinary>.old back at ServiceBinary,
// with symbolic links followed, and refuses a record of an update to another path. It starts the
// service also when it was stopped before.
//
// When either command cannot put the previous binary back, it starts the service again and the error
// names the backup and the binary, so that an operator can move the file by hand, or says that there is
// no backup. When it was the stop that failed, the error also says to check that the service runs: a
// service manager may finish that stop after the start.
//
// # A service that runs as another account
//
// The command may run as root while the service runs as an unprivileged [service.Config.User]: a
// [selfupdate.FileStore] then keeps the record readable by the account that owns its directory,
// which must be the service's. Such a service cannot restore the backup by itself, because it cannot
// write in the directory of the binary, so the command does it. The service must not be given that
// access while root runs the command: an account that can replace the binary has its own code run as
// root at the next update. The record belongs to the service's account, which can write anything in
// it, so the commands take from it only what became of the update. They move no file it names, and give
// up on one they cannot read.
//
// A service whose account may write there, root's included, rolls back by itself. Under systemd the
// sandbox of the unit makes /usr and the home directories read-only to every account, so this also
// needs [service.WithSelfUpdate]; without it the command restores the backup, as long as it is still
// waiting.
//
// The [update.Config] StateDir of a command root runs must be a directory of root's that no other
// account can write in, not inside the record's, and so must every directory above it: the command
// trusts what it reads there, and an account that can write there could make root write to other
// files. In a directory another account owns, or below one, the command keeps and reads nothing, so
// the highest version applied is neither recorded nor held against a downgrade and no response is
// cached, but it still updates. Nothing refuses a directory of root's that another account can write
// in, and the command trusts what is there.
//
// # The guard of the backup
//
// The backup a pending update keeps is protected only through the BackupGuard of every
// [update.Config] that can remove it. On Windows the pre-run hooks of
// [update.Config.UpdateCheckHooks] remove a stale backup with [update.Config.RemoveStaleBackup],
// so the tool builds one Config with BackupGuard set to the Machine and passes it both to
// NewUpdate and to those hooks. NewUpdate sets the guard on its own copy only and cannot check
// the other.
func NewUpdate(cfg UpdateConfig) []*spec.Command {
	if cfg.Machine == nil {
		panic("daemoncmd: NewUpdate: Machine is nil")
	}
	if cfg.Manager == nil {
		panic("daemoncmd: NewUpdate: Manager is nil")
	}

	u := &updater{
		machine: cfg.Machine,
		manager: cfg.Manager,
		binary:  cfg.ServiceBinary,
		timeout: cfg.ConfirmTimeout,
		clock:   cfg.Clock,
	}
	if u.timeout <= 0 {
		u.timeout = DefaultConfirmTimeout
	}
	if u.clock == nil {
		u.clock = clock.System()
	}

	ucfg := cfg.Update
	ucfg.BackupGuard = backupGuard{u}
	return append(updatecmd.Commands(ucfg, updatecmd.WithInstalled(u.installed)), &spec.Command{
		Name:    rollbackName,
		Summary: "Put the previous binary back while an update is not confirmed",
		Description: "Stop the service, put back the binary the last update replaced and start the " +
			"service again. Refused once the update is confirmed or rolled back.",
		Args:        spec.NoArgs(),
		Run:         u.rollback,
		Annotations: map[string]string{spec.SkipUpdateCheck: ""},
	})
}

// updater runs what the commands of [NewUpdate] do to the service and the record.
type updater struct {
	machine *selfupdate.Machine
	manager ManagerFunc
	binary  string
	timeout time.Duration
	clock   clock.Clock
}

// backupGuard is the Machine as the [update.BackupGuard] of the update command, its reads of the record
// held to the time limit.
type backupGuard struct{ u *updater }

// BackupInUse implements [update.BackupGuard].
func (g backupGuard) BackupInUse(ctx context.Context) (inUse bool, err error) {
	err = g.u.bounded(ctx, func(ctx context.Context) (err error) {
		inUse, err = g.u.machine.BackupInUse(ctx)
		return err
	})
	return inUse, err
}

// installed records a as pending and brings the service onto the installed binary.
func (u *updater) installed(ctx context.Context, inv *spec.Invocation, a updatecmd.Applied) error {
	p := selfupdate.Pending{
		FromVersion: a.From,
		ToVersion:   a.To,
		Target:      a.Installed.Path(),
		Backup:      a.Installed.Backup(),
	}

	// An installed binary with no record is never judged, so a cancelled run still records it.
	err := u.bounded(context.WithoutCancel(ctx), func(ctx context.Context) error { return u.machine.Begin(ctx, p) })
	if err != nil {
		if rbErr := a.Installed.Rollback(); rbErr != nil {
			return &messageError{
				msg: fmt.Sprintf("%s is installed, but recording the update failed: %v; rolling it back "+
					"failed too, and the previous binary stays at %s: %v", a.To, err, p.Backup, rbErr),
				err: errors.Join(err, rbErr),
			}
		}
		msg := fmt.Sprintf("recording the update to %s failed, and it is rolled back: %v", a.To, err)
		if errors.Is(err, context.Canceled) {
			// The store may write the record after Begin gave up on it. Abandon waits for that write.
			abandonErr := u.bounded(context.WithoutCancel(ctx), func(ctx context.Context) error {
				return u.machine.Abandon(ctx, "the update was rolled back, since it was not recorded in time")
			})
			if abandonErr != nil && !errors.Is(abandonErr, selfupdate.ErrNoPendingUpdate) {
				msg += fmt.Sprintf("; settling its record failed too, and until the service next starts the record may refuse another update: %v", abandonErr)
				err = errors.Join(err, abandonErr)
			}
		}
		return &messageError{msg: msg, err: err}
	}

	return u.restart(ctx, inv, a)
}

// restart brings the service onto the binary a installed, as the state the service manager reports
// allows.
func (u *updater) restart(ctx context.Context, inv *spec.Invocation, a updatecmd.Applied) error {
	version, target := a.To, a.Installed.Path()
	if !samePath(target, u.binary) {
		unmanaged(inv, target)
		return nil
	}

	mgr, err := u.manager(ctx, inv)
	if err != nil {
		if unmanagedError(err) {
			unmanaged(inv, target)
			return nil
		}
		inv.Warning("the service manager cannot be asked about the service: %v; restart it yourself "+
			"to run %s", err, version)
		return nil
	}

	st, err := u.readStatus(ctx, mgr)
	if unmanagedError(err) {
		unmanaged(inv, target)
		return nil
	}

	switch st.State {
	case service.StateNotInstalled:
		unmanaged(inv, target)
	case service.StateRunning:
		err := u.bounded(ctx, mgr.Restart)
		if errors.Is(err, service.ErrPrivilegesRequired) {
			return u.unconfirmed(a, fmt.Sprintf("the service was not restarted: %v", err), err)
		}
		return u.follow(ctx, inv, mgr, a, err)
	case service.StateStopped:
		inv.Info("the service is stopped; it runs %s when next started", version)
	case service.StateStarting:
		inv.Info("the service is starting; the next launch runs the new binary")
	case service.StateFailed:
		inv.Warning("the service is %s; start it by hand to run %s", describe(st), version)
	default:
		inv.Warning("the state of the service is %s; restart it yourself to run %s", describe(st), version)
	}
	return nil
}

// follow waits until the outcome of the update a is known and acts on it, as [NewUpdate] describes.
// restartErr is the error of the restart, which may be nil.
func (u *updater) follow(ctx context.Context, inv *spec.Invocation, mgr service.Manager, a updatecmd.Applied, restartErr error) error {
	rec, recErr := u.await(ctx)
	if done, err := outcome(inv, a, rec); done {
		return err
	}
	if rec.RestoreNeeded {
		reason := fmt.Sprintf("the service asks for a rollback: %q", rec.Reason)
		return u.restoreUpdate(ctx, inv, mgr, a, reason, reason)
	}
	if err := ctx.Err(); err != nil {
		return u.unconfirmed(a, "the wait for the service was interrupted", err)
	}

	st, err := u.readStatus(ctx, mgr)
	switch {
	case st.State == service.StateUnknown:
		return u.unconfirmed(a, "the state of the service is "+describe(st), err)
	case st.State != service.StateRunning:
		// The record's reason is served over HTTP, where the details of a service manager, which may name
		// paths and accounts, are not reported.
		reason := fmt.Sprintf("the service is %s %s after the restart", st.State, u.timeout)
		detail := fmt.Sprintf("the service is %s %s after the restart", describe(st), u.timeout)
		if restartErr != nil {
			detail += fmt.Sprintf(", which failed: %v", restartErr)
		}
		return u.restoreUpdate(ctx, inv, mgr, a, reason, detail)
	case recErr != nil:
		return u.unconfirmed(a, fmt.Sprintf("its record cannot be read: %v", recErr), recErr)
	case restartErr != nil:
		return u.unconfirmed(a, fmt.Sprintf("restarting the service failed: %v", restartErr), restartErr)
	}
	inv.Warning("%v", u.unconfirmed(a, fmt.Sprintf("the service runs but has not confirmed the update %s after the restart", u.timeout), nil))
	return nil
}

// await reads the record until it says what became of the update or that a restore is needed, and
// returns it. When ctx ends or the time limit passes first, it returns what a last read finds.
func (u *updater) await(ctx context.Context) (selfupdate.Record, error) {
	limited, stop := u.limit(ctx)
	defer stop()
	for {
		rec, _ := u.machine.State(limited)
		if rec.Status == selfupdate.StatusConfirmed || rec.Status == selfupdate.StatusRolledBack || rec.RestoreNeeded {
			return rec, nil
		}
		if u.clock.Sleep(limited, pollInterval) != nil {
			return u.state(ctx)
		}
	}
}

// outcome reports whether rec says that the update a is over, and the error the command then
// returns. It removes the backup of a confirmed update. The reason of a rollback is quoted: the
// service's account writes it, and it reaches the operator's terminal.
func outcome(inv *spec.Invocation, a updatecmd.Applied, rec selfupdate.Record) (bool, error) {
	switch rec.Status {
	case selfupdate.StatusConfirmed:
		if err := a.Installed.Discard(); err != nil && !errors.Is(err, fs.ErrNotExist) {
			inv.Warning("the previous binary is left at %s: %v", a.Installed.Backup(), err)
		}
		inv.Info("the service is restarted and runs %s", a.To)
		return true, nil
	case selfupdate.StatusRolledBack:
		// A build of another version records a rollback without moving a file.
		if _, err := os.Lstat(a.Installed.Backup()); err == nil {
			return true, fmt.Errorf("the update to %s is recorded as rolled back, but %s is still installed: %q; "+
				"the previous binary is kept at %s", a.To, a.To, rec.Reason, a.Installed.Backup())
		}
		return true, fmt.Errorf("%s does not work, and the service has put the previous version back: %q", a.To, rec.Reason)
	default:
		return false, nil
	}
}

// restoreUpdate puts the binary a replaced back, records reason, and returns the error the command then
// fails with, which gives detail in its place. An update the service settles before it is stopped is
// left as the service settled it.
func (u *updater) restoreUpdate(ctx context.Context, inv *spec.Invocation, mgr service.Manager, a updatecmd.Applied, reason, detail string) error {
	settled, err := u.restore(ctx, mgr, a.Installed.Path(), a.Installed.Backup(), reason)
	if settled {
		rec, _ := u.state(ctx)
		if err != nil {
			return fmt.Errorf("the service has settled the update to %s, recorded as %q, but %w", a.To, rec.Status, err)
		}
		if done, err := outcome(inv, a, rec); done {
			return err
		}
		return fmt.Errorf("%s is installed, but the record no longer says what became of it", a.To)
	}
	if err != nil {
		return &messageError{msg: fmt.Sprintf("%s does not work: %s; %v", a.To, detail, err), err: err}
	}
	return fmt.Errorf("%s does not work, and the previous version is back: %s", a.To, detail)
}

// rollback runs update-rollback.
func (u *updater) rollback(ctx context.Context, inv *spec.Invocation) error {
	mgr, err := privileged(ctx, u.manager, inv)
	if err != nil {
		return err
	}
	rec, err := u.state(ctx)
	if err != nil {
		return err
	}
	if rec.Status != selfupdate.StatusPending {
		return selfupdate.ErrNoPendingUpdate
	}

	// The record belongs to the service's account, so its paths are only compared.
	target := resolvePath(u.binary)
	backup := target + backupSuffix
	if rec.Target != target || rec.Backup != backup {
		return fmt.Errorf("the pending update is not one of the service's binary: the record names %q with the backup %q, "+
			"and the service runs %s", rec.Target, rec.Backup, target)
	}

	settled, err := u.restore(ctx, mgr, target, backup, "rolled back by an operator with "+rollbackName)
	if settled {
		return errors.Join(selfupdate.ErrNoPendingUpdate, err)
	}
	if err != nil {
		return err
	}
	inv.Success("the previous binary is back at %s, and the service is started", target)
	return nil
}

// restore stops the service, puts backup back over target, records the pending update rolled back
// with reason and starts the service, whatever became of the steps before. A cancelled ctx does not cut
// it short, which would leave the service stopped. It reports whether the service had settled the update
// by the time it stopped, so that nothing was put back; an error beside it is then that of the start.
func (u *updater) restore(ctx context.Context, mgr service.Manager, target, backup, reason string) (settled bool, err error) {
	ctx = context.WithoutCancel(ctx)
	byHand := fmt.Sprintf("the previous binary is kept at %s: stop the service, move that file to %s and start the service", backup, target)
	var (
		restored bool
		after    string
	)
	if err = u.bounded(ctx, mgr.Stop); err != nil {
		err = &messageError{msg: fmt.Sprintf("stopping the service failed: %v; check that the service runs, since it may stop later; %s", err, byHand), err: err}
	} else {
		err = u.bounded(ctx, func(ctx context.Context) (err error) {
			restored, err = u.machine.Restore(ctx, target, backup, reason)
			return err
		})
		switch {
		case errors.Is(err, selfupdate.ErrNoPendingUpdate):
			settled, err = true, nil
		case restored && err != nil:
			err = &messageError{
				msg: fmt.Sprintf("the previous binary is back at %s, and its next start records the rollback, which could not be recorded: %v", target, err),
				err: err,
			}
		case errors.As(err, new(*selfupdate.NoBackupError)):
			err = &messageError{
				msg: fmt.Sprintf("putting the previous binary back failed: %v; the binary at %s may already be the previous one", err, target),
				err: err,
			}
		case err != nil:
			err = &messageError{msg: fmt.Sprintf("putting the previous binary back failed: %v; %s", err, byHand), err: err}
		default:
			after = fmt.Sprintf("the previous binary is back at %s, but ", target)
		}
	}

	// A stop that failed or was given up on may still have stopped the service. One still under way can
	// outlast this start, hence the advice in its error.
	if startErr := u.bounded(ctx, mgr.Start); startErr != nil {
		err = errors.Join(err, fmt.Errorf("%sstarting the service failed: %w", after, startErr))
	}
	return settled, err
}

// state reads the record, for at most the time limit.
func (u *updater) state(ctx context.Context) (rec selfupdate.Record, err error) {
	err = u.bounded(ctx, func(ctx context.Context) (err error) {
		rec, err = u.machine.State(ctx)
		return err
	})
	return rec, err
}

// bounded runs do with a context that ends with ctx or after the time limit.
func (u *updater) bounded(ctx context.Context, do func(context.Context) error) error {
	limited, stop := u.limit(ctx)
	defer stop()
	err := do(limited)
	if err != nil && limited.Err() != nil && ctx.Err() == nil {
		// The limit cancels, but the error is no cancellation the operator asked for.
		return &messageError{
			msg: fmt.Sprintf("gave up after %s: %v", u.timeout, err),
			err: besideCancellation(context.DeadlineExceeded, err),
		}
	}
	return err
}

// limit returns a context that ends with ctx or after the time limit on the clock, and the function
// that releases it.
func (u *updater) limit(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := u.clock.AfterFunc(u.timeout, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// errUnconfirmed is what the error of an update left pending holds beside the error it came with.
var errUnconfirmed = errors.New("update not confirmed")

// unconfirmed is the error of an update left pending: what says what was observed, and err, which may
// be nil, is the error it came with. It holds errUnconfirmed too, since an app writes nothing for an
// interrupted command whose error is only a cancellation, and the operator needs what it says.
func (u *updater) unconfirmed(a updatecmd.Applied, what string, err error) error {
	return &messageError{
		msg: fmt.Sprintf("%s is installed, but %s; the update stays pending and the previous binary stays at %s; "+
			"when the service does not work, %s puts it back", a.To, what, a.Installed.Backup(), rollbackName),
		err: errors.Join(errUnconfirmed, err),
	}
}

// readStatus returns the status mgr reports. When mgr fails, it returns an unknown status whose
// detail is the error, together with that error, and never the status mgr returned beside it.
func (u *updater) readStatus(ctx context.Context, mgr service.Manager) (st service.Status, err error) {
	err = u.bounded(ctx, func(ctx context.Context) (err error) {
		st, err = mgr.Status(ctx)
		return err
	})
	if err != nil {
		return service.Status{State: service.StateUnknown, Detail: err.Error()}, err
	}
	return st, nil
}

// unmanaged says that no service manager restarts the binary at path.
func unmanaged(inv *spec.Invocation, path string) {
	inv.Warning("no service manager runs %s; a running instance keeps the old version and stays "+
		"down once it exits — restart it yourself", path)
}

// unmanagedError reports whether err says that no service manager can run the daemon here.
func unmanagedError(err error) bool {
	return errors.Is(err, service.ErrNotInstalled) ||
		errors.Is(err, service.ErrContainer) ||
		errors.Is(err, service.ErrUnsupported)
}

// describe is the state of st followed by its detail, when it has one.
func describe(st service.Status) string {
	if st.Detail == "" {
		return st.State.String()
	}
	return st.State.String() + " (" + st.Detail + ")"
}

// samePath reports whether a and b name the same file once each has its symbolic links followed
// and is made absolute. A path whose links cannot be followed, a missing file among them, is
// compared as it is, made absolute. An empty path resolves to the working directory, a directory,
// so it never names the installed binary. Windows compares paths without regard to case, as its
// file systems do.
func samePath(a, b string) bool {
	ra, rb := resolvePath(a), resolvePath(b)
	return ra == rb || runtime.GOOS == "windows" && strings.EqualFold(ra, rb)
}

// resolvePath returns p with its symbolic links followed when they can be, made absolute when it
// can be.
func resolvePath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return p
}
