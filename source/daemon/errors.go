package daemon

import (
	"errors"
	"fmt"
)

// ErrReloadTimeout reports that a reload round's deadline passed before every member offered the
// configuration had taken it: while a member's Reload was running, or between two Reloads.
var ErrReloadTimeout = errors.New("daemon: member reload timed out")

// ErrRestartRequired reports that a member asked for the process to be restarted. Test for it with
// RestartRequested, which also looks through joined errors.
var ErrRestartRequired = errors.New("daemon: restart required")

// ErrBackupKept is matched by the error of an UpdateGuard's Confirm that recorded the update as good
// and could not remove the backup of the previous binary.
var ErrBackupKept = errors.New("daemon: update confirmed, backup not removed")

// ErrAlreadyRunning reports that another instance of the tool holds the instance lock. The error
// AcquireInstance returns is an *AlreadyRunningError, which matches it under errors.Is.
var ErrAlreadyRunning = errors.New("daemon: already running")

// AlreadyRunningError reports that another instance holds the instance lock at Path. PID is the
// process id the holder recorded, and 0 when the record is missing or unreadable. The lock alone
// decides which instance runs; PID only describes the holder, and may name a previous holder in
// the moment between a new holder's acquire and its rewrite of the record.
type AlreadyRunningError struct {
	Path string
	PID  int

	err error
}

// Error names the lock file and, when known, the pid of the holder.
func (e *AlreadyRunningError) Error() string {
	if e.PID > 0 {
		return fmt.Sprintf("daemon: already running (pid %d, lock %s)", e.PID, e.Path)
	}

	return fmt.Sprintf("daemon: already running (lock %s)", e.Path)
}

// Is reports whether target is ErrAlreadyRunning.
func (e *AlreadyRunningError) Is(target error) bool {
	return target == ErrAlreadyRunning
}

// Unwrap returns the error of the lock attempt, which wraps filelock.ErrLocked.
func (e *AlreadyRunningError) Unwrap() error {
	return e.err
}
