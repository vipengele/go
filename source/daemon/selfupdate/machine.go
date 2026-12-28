package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/logging"
)

// Pending describes an update Begin records: the binary at Target is about to be replaced by
// ToVersion, and the previous binary is kept at Backup.
type Pending struct {
	// FromVersion is the version running when the update begins.
	FromVersion string
	// ToVersion is the version being installed. It is required.
	ToVersion string
	// Target is the path of the binary being replaced. It is required.
	Target string
	// Backup is the path the previous binary is kept at. It is required.
	Backup string
}

// Machine moves a Record in a Store through the statuses of a self-update, judged against the
// version of the running build. Each method reads and writes the record within one Store.Update,
// so steps run by different processes never interleave. A version is compared with a leading "v"
// ignored on both sides, so "1.2.3" and "v1.2.3" are the same build.
type Machine struct {
	store           Store
	running         string
	clock           clock.Clock
	maxBootAttempts int

	// logger is the logger given to WithLogger, nil when none was: Apply then logs through
	// logging.Default(), which writes through slog.Default() as it is when each record is written.
	logger *logging.Logger
	// label is the service label Apply's supervisor check matches against XPC_SERVICE_NAME.
	label string
	// lookupEnv reads the environment for Apply's supervisor check, as os.LookupEnv does.
	lookupEnv func(string) (string, bool)

	// restore puts the backup the record names back over its target. It returns *NoBackupError
	// when the backup is absent, having touched nothing.
	restore func(Record) error
	// removeFile removes the file at a path, as os.Remove does.
	removeFile func(string) error
}

// New returns a Machine over store for a build running runningVersion. It refuses a nil store and
// reports the error of any Option that rejects its argument.
func New(store Store, runningVersion string, opts ...Option) (*Machine, error) {
	if store == nil {
		return nil, errors.New("selfupdate: nil store")
	}

	ops := osFSOps()

	m := &Machine{
		store:           store,
		running:         runningVersion,
		clock:           clock.System(),
		maxBootAttempts: defaultMaxBootAttempts,
		restore:         func(rec Record) error { return restoreBackup(ops, rec) },
		removeFile:      ops.remove,
		lookupEnv:       os.LookupEnv,
	}

	for _, opt := range opts {
		if err := opt(m); err != nil {
			return nil, err
		}
	}

	return m, nil
}

// State returns the stored Record.
func (m *Machine) State(ctx context.Context) (Record, error) {
	rec, err := m.store.Load(ctx)
	if err != nil {
		return Record{}, fmt.Errorf("selfupdate: state: %w", err)
	}

	return rec, nil
}

// BackupInUse reports whether an update is pending, so that its backup must be kept. A record
// that cannot be read is an error, on which a caller keeps the backup.
func (m *Machine) BackupInUse(ctx context.Context) (bool, error) {
	rec, err := m.store.Load(ctx)
	if err != nil {
		return false, fmt.Errorf("selfupdate: backup in use: %w", err)
	}

	return rec.Status == StatusPending, nil
}

// Begin records the update p as pending, with no boot attempts, started now. It keeps the
// FailedRounds of a record rolled back for the same version and starts at zero for any other. It
// returns ErrUpdatePending while another update is pending, and an error when p lacks ToVersion,
// Target or Backup. The wait a Service leaves after a failed round does not bind Begin, so an
// operator can install a rolled-back release at once.
func (m *Machine) Begin(ctx context.Context, p Pending) error {
	switch {
	case p.ToVersion == "":
		return errors.New("selfupdate: begin: empty ToVersion")
	case p.Target == "":
		return errors.New("selfupdate: begin: empty Target")
	case p.Backup == "":
		return errors.New("selfupdate: begin: empty Backup")
	}

	return m.change(ctx, "begin", func(rec Record) (*Record, error) {
		if rec.Status == StatusPending {
			return nil, ErrUpdatePending
		}

		failedRounds := 0
		if rec.Status == StatusRolledBack && sameVersion(rec.ToVersion, p.ToVersion) {
			failedRounds = rec.FailedRounds
		}

		now := m.clock.Now()

		return &Record{
			Status:       StatusPending,
			FromVersion:  p.FromVersion,
			ToVersion:    p.ToVersion,
			Target:       p.Target,
			Backup:       p.Backup,
			FailedRounds: failedRounds,
			StartedAt:    now,
			UpdatedAt:    now,
		}, nil
	})
}

// Boot judges a boot of the running build and reports whether the update it belongs to is rolled
// back, by this call or by another caller between the count and the rollback, in which case the
// caller exits so the restored binary is started.
//
// With no update pending, it removes a leftover <target>.failed, ignoring any error, and changes
// nothing. With an update pending for another version than the running one, the update is not
// what runs (it never installed, its rollback was not recorded, or the binary was replaced), so
// Boot records rolled_back without touching a file or counting an attempt, and counts a failed
// round whatever the boot attempts: a build that stops before it calls Boot leaves none, like an
// install that stopped before the swap, and the record does not tell them apart. With the running
// version pending, Boot counts and stores the attempt first, so that a build that crashes before
// confirming still uses it up, and rolls back once the count passes the limit of
// WithMaxBootAttempts. A failed store of the attempt is an error and never rolls back. When the
// record is already rolled_back for the running version by the time Boot rolls back, another caller
// has restored the backup, and Boot returns true without restoring it again.
//
// A rollback restores the backup before it records rolled_back. A restore that fails, a missing
// backup included, is returned and leaves the record pending. When it fails because the process may
// not write in the directory of the binary, or the file system is read-only, the record also says so
// in RestoreNeeded and Reason, for a process that may to call Restore; the next boot still tries.
// When the restore succeeds and the
// record cannot be stored, Boot returns true with the error: the backup is in place, and the next
// boot, running the restored version, records rolled_back.
func (m *Machine) Boot(ctx context.Context) (bool, error) {
	var (
		pending bool
		target  string
		counted Record
	)

	err := m.change(ctx, "boot", func(rec Record) (*Record, error) {
		switch {
		case rec.Status != StatusPending:
			target = rec.Target
			return nil, nil
		case !sameVersion(rec.ToVersion, m.running):
			return m.rolledBack(rec, m.notRunningReason(rec)), nil
		}

		pending = true
		rec.BootAttempts++
		rec.UpdatedAt = m.clock.Now()
		counted = rec

		return &rec, nil
	})
	if err != nil {
		return false, err
	}

	if !pending {
		if target != "" {
			_ = m.removeFile(target + failedSuffix)
		}

		return false, nil
	}

	if counted.BootAttempts <= m.maxBootAttempts {
		return false, nil
	}

	reason := fmt.Sprintf("boot attempt %d of %s exceeds the limit of %d", counted.BootAttempts,
		counted.ToVersion, m.maxBootAttempts)

	return m.rollBack(ctx, "boot", reason)
}

// MarkFailed rolls the pending update back at once, whatever its boot attempts, recording reason,
// and reports whether the update the running build belongs to is rolled back, in which case the
// caller exits so the restored binary is started. A record already rolled_back for the running
// version is reported true without a restore or a write: the binary of this build is gone. It
// returns ErrNotUpdatedBuild when the update pending is for another version, and false with a nil
// error when no update is pending and none was rolled back for the running version. A failed
// restore or store is reported as Boot reports it.
func (m *Machine) MarkFailed(ctx context.Context, reason string) (bool, error) {
	return m.rollBack(ctx, "mark failed", reason)
}

// Confirm records the pending update as confirmed and then removes its backup. It does nothing
// when no update is pending and returns ErrNotUpdatedBuild when the running version is not the
// pending one. A backup already gone counts as removed; any other removal failure is a
// *BackupRemovalError, and the record stays confirmed.
func (m *Machine) Confirm(ctx context.Context) error {
	var backup string

	confirmed := false

	err := m.change(ctx, "confirm", func(rec Record) (*Record, error) {
		switch {
		case rec.Status != StatusPending:
			return nil, nil
		case !sameVersion(rec.ToVersion, m.running):
			return nil, ErrNotUpdatedBuild
		}

		confirmed = true
		backup = rec.Backup
		rec.Status = StatusConfirmed
		rec.Reason = ""
		rec.UpdatedAt = m.clock.Now()

		return &rec, nil
	})
	if err != nil || !confirmed || backup == "" {
		return err
	}

	if err := m.removeFile(backup); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return &BackupRemovalError{Path: backup, Err: err}
	}

	return nil
}

// Restore puts the previous binary back for a service that cannot, and records the pending update
// rolled_back with reason and one more failed round, both under one Store.Update. It renames backup
// over target and never reads either path from the record, which belongs to the service's account and
// could name any file. It asks nothing of the running version, so the caller may be any build of the
// tool, and it neither stops nor starts the service.
//
// It reports whether the backup is in place. An update that is not pending is ErrNoPendingUpdate, with
// nothing touched. A failed restore is returned and leaves the record as it is. When the restore
// succeeds and the record cannot be stored, Restore returns true with the error, and the next Boot of
// the restored build records rolled_back.
func (m *Machine) Restore(ctx context.Context, target, backup, reason string) (bool, error) {
	restored := false

	err := m.change(ctx, "restore", func(rec Record) (*Record, error) {
		if rec.Status != StatusPending {
			return nil, ErrNoPendingUpdate
		}

		if err := m.restore(Record{Target: target, Backup: backup}); err != nil {
			return nil, err
		}

		restored = true

		return m.rolledBack(rec, reason), nil
	})

	return restored, err
}

// UncountBoot takes back the boot attempt Boot counted, for a run that ended with the build neither
// proved nor failed, as one stopped while it waited for a database that is down. It counts down the
// attempts of the update pending for the running version, never below zero, and does nothing with no
// such update.
func (m *Machine) UncountBoot(ctx context.Context) error {
	return m.change(ctx, "uncount boot", func(rec Record) (*Record, error) {
		if rec.Status != StatusPending || !sameVersion(rec.ToVersion, m.running) || rec.BootAttempts == 0 {
			return nil, nil
		}

		rec.BootAttempts--
		rec.UpdatedAt = m.clock.Now()

		return &rec, nil
	})
}

// Abandon records the update pending for another version than the running one as rolled_back
// with reason, and touches no file but the record: no backup is restored or removed. A caller uses
// it when installing the update failed after Begin recorded it pending and the binary was not
// swapped, so the record is settled at once and a later Begin may retry. The updated build is then
// known not to have run, so Abandon counts no failed round, where Boot would count one on the next
// start. When the executable may not be as it was, the caller leaves the record pending for Boot,
// which judges the binary that actually starts.
//
// Abandon refuses, writing nothing, a record that is not pending with ErrNoPendingUpdate and an
// update pending for the running version with ErrUpdateRunning: the swap happened, and Boot judges
// it.
func (m *Machine) Abandon(ctx context.Context, reason string) error {
	return m.change(ctx, "abandon", func(rec Record) (*Record, error) {
		switch {
		case rec.Status != StatusPending:
			return nil, ErrNoPendingUpdate
		case sameVersion(rec.ToVersion, m.running):
			return nil, ErrUpdateRunning
		}

		rec.Status = StatusRolledBack
		rec.Reason = reason
		rec.UpdatedAt = m.clock.Now()

		return &rec, nil
	})
}

// rollBack restores the backup of the update pending for the running version and records it
// rolled_back with reason and one more failed round, both under one Store.Update, and reports
// whether the update the running build belongs to is rolled back, by this call or by another caller
// before it. A restore this process has no right to make is recorded with RestoreNeeded and returned. A
// record already rolled_back for the running version is reported true with nothing
// restored or written. Any other record that is not pending is reported false with a nil error; an
// update pending for another version is ErrNotUpdatedBuild.
func (m *Machine) rollBack(ctx context.Context, op, reason string) (bool, error) {
	var (
		rolledBack bool
		refused    error
	)

	err := m.change(ctx, op, func(rec Record) (*Record, error) {
		switch {
		case rec.Status == StatusRolledBack && sameVersion(rec.ToVersion, m.running):
			rolledBack = true
			return nil, nil
		case rec.Status != StatusPending:
			return nil, nil
		case !sameVersion(rec.ToVersion, m.running):
			return nil, ErrNotUpdatedBuild
		}

		if err := m.restore(rec); err != nil {
			cause := noWriteAccess(err)
			if cause == nil {
				return nil, err
			}

			refused = err
			rec.RestoreNeeded = true
			rec.Reason = fmt.Sprintf("%s; the service cannot put the previous binary back: %v", reason, cause)
			rec.UpdatedAt = m.clock.Now()

			return &rec, nil
		}

		rolledBack = true

		return m.rolledBack(rec, reason), nil
	})
	if refused != nil {
		return false, errors.Join(refused, err)
	}

	return rolledBack, err
}

// rolledBack returns rec settled as rolled back for reason, with one more failed round.
func (m *Machine) rolledBack(rec Record, reason string) *Record {
	rec.Status = StatusRolledBack
	rec.FailedRounds++
	rec.Reason = reason
	rec.UpdatedAt = m.clock.Now()

	return &rec
}

// noWriteAccess returns the error that says why a file operation was refused when err is one of a
// missing right or a read-only file system, and nil otherwise. It names no path: a Record's Reason is
// served over HTTP, where the paths are not reported.
func noWriteAccess(err error) error {
	for _, cause := range []error{fs.ErrPermission, syscall.EROFS} {
		if errors.Is(err, cause) {
			return cause
		}
	}

	return nil
}

// notRunningReason says why a record pending for another version than the running one is rolled
// back without a restore.
func (m *Machine) notRunningReason(rec Record) string {
	if rec.FromVersion != "" && sameVersion(m.running, rec.FromVersion) {
		return fmt.Sprintf("%s is running instead of %s: the update did not install, or its rollback was not recorded",
			m.running, rec.ToVersion)
	}

	return fmt.Sprintf("%s is running instead of %s: the binary was replaced outside the update",
		m.running, rec.ToVersion)
}

// sameVersion reports whether a and b name the same version, ignoring a leading "v" on either, so
// a build that reports "1.2.3" is the one a release tagged "v1.2.3" installed. Compared exactly,
// such a build never counts its boots against its own update, and its rollback never happens.
func sameVersion(a, b string) bool {
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}

// change applies fn to the stored record under one Store.Update. fn returns the record to store,
// nil to store nothing, and an error that aborts the update. RestoreNeeded is stored only with a
// pending record. change returns fn's error as it is
// and wraps any error of the store with op.
func (m *Machine) change(ctx context.Context, op string, fn func(Record) (*Record, error)) error {
	// unchanged aborts the Update without a write: an fn error is the only way to make a Store
	// write nothing.
	unchanged := errors.New("selfupdate: record unchanged")

	var fnErr error

	err := m.store.Update(ctx, func(rec Record) (Record, error) {
		next, err := fn(rec)

		switch {
		case err != nil:
			fnErr = err
			return rec, err
		case next == nil:
			return rec, unchanged
		default:
			next.RestoreNeeded = next.RestoreNeeded && next.Status == StatusPending
			return *next, nil
		}
	})

	switch {
	case err == nil, errors.Is(err, unchanged):
		return nil
	case fnErr != nil && errors.Is(err, fnErr):
		return fnErr
	default:
		return fmt.Errorf("selfupdate: %s: %w", op, err)
	}
}
