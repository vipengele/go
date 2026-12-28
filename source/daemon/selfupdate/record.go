package selfupdate

import (
	"fmt"
	"time"
)

// Status is the stage of a self-update. The zero Status is StatusIdle.
//
// It is stored by name, "idle", "pending", "confirmed" or "rolled_back". Any other name does not
// decode, so a record holding a status this build does not know is corrupt rather than idle.
type Status string

const (
	// StatusIdle means no update is in progress: none was begun, or the last one is settled and
	// forgotten. It is the zero Status.
	StatusIdle Status = ""
	// StatusPending means a new binary is installed and has not yet been confirmed.
	StatusPending Status = "pending"
	// StatusConfirmed means the updated build was confirmed and its backup released.
	StatusConfirmed Status = "confirmed"
	// StatusRolledBack means the backup was restored over the target.
	StatusRolledBack Status = "rolled_back"
)

// idleName is the stored name of StatusIdle.
const idleName = "idle"

// String returns the status's stored name: "idle" for the zero Status.
func (s Status) String() string {
	if s == StatusIdle {
		return idleName
	}

	return string(s)
}

// MarshalText returns the status's stored name. A Status outside the four is an error.
func (s Status) MarshalText() ([]byte, error) {
	switch s {
	case StatusIdle, StatusPending, StatusConfirmed, StatusRolledBack:
		return []byte(s.String()), nil
	default:
		return nil, fmt.Errorf("selfupdate: unknown status %q", string(s))
	}
}

// UnmarshalText reads a stored name. "idle" and the empty name are StatusIdle; any name but the
// four is an error.
func (s *Status) UnmarshalText(text []byte) error {
	switch name := string(text); name {
	case idleName, "":
		*s = StatusIdle
	case string(StatusPending), string(StatusConfirmed), string(StatusRolledBack):
		*s = Status(name)
	default:
		return fmt.Errorf("selfupdate: unknown status %q", name)
	}

	return nil
}

// Record is the stored state of a self-update. The zero Record is idle.
//
// It is stored as JSON with the keys "status", always written, and "from_version", "to_version",
// "target", "backup", "boot_attempts", "failed_rounds", "restore_needed", "reason", "started_at" and
// "updated_at", each omitted when zero.
type Record struct {
	// Status is the update's stage.
	Status Status `json:"status"`
	// FromVersion is the version that was running when the update began.
	FromVersion string `json:"from_version,omitzero"`
	// ToVersion is the version the update installed.
	ToVersion string `json:"to_version,omitzero"`
	// Target is the path of the installed binary. It is stored so that a process other than the
	// one that installed it can roll back.
	Target string `json:"target,omitzero"`
	// Backup is the path of the previous binary, which a rollback renames over Target.
	Backup string `json:"backup,omitzero"`
	// BootAttempts counts the boots of the updated build while the record is pending.
	BootAttempts int `json:"boot_attempts,omitzero"`
	// FailedRounds counts the updates to ToVersion in a row that Boot or MarkFailed settled as rolled
	// back. An install that failed and was settled by Abandon adds none. A Service waits longer after each before
	// it installs ToVersion again.
	FailedRounds int `json:"failed_rounds,omitzero"`
	// RestoreNeeded says that the pending update has to be rolled back and that the service may not
	// write in the directory of the binary, so another process has to call Machine.Restore. It is
	// false in every other Status.
	RestoreNeeded bool `json:"restore_needed,omitzero"`
	// Reason says why the record reached its Status, such as the cause of a rollback, or, while it is
	// pending, why RestoreNeeded is set.
	Reason string `json:"reason,omitzero"`
	// StartedAt is when the update began.
	StartedAt time.Time `json:"started_at,omitzero"`
	// UpdatedAt is when the record last changed.
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// retryAt returns when a Service may install ToVersion again, retryWait after the record was rolled
// back, and whether it still waits at now. It does not wait when the record is not rolled back or
// holds no failed round.
//
// It does not wait either when the rollback lies further ahead of now than the wait itself. The clock
// is then wrong, or was when the record was written, and nothing tells which: installing early costs
// one more round that is rolled back, while waiting could hold a good release back for years. A
// smaller step back of the clock keeps the wait, which so never lasts more than twice its length. A
// rollback recorded with the clock behind is not detected: once the clock is set right the wait ends
// early.
func (r Record) retryAt(now time.Time) (time.Time, bool) {
	if r.Status != StatusRolledBack || r.FailedRounds == 0 {
		return time.Time{}, false
	}

	wait := retryWait(r.FailedRounds)
	if r.UpdatedAt.Sub(now) > wait {
		return time.Time{}, false
	}

	at := r.UpdatedAt.Add(wait)

	return at, now.Before(at)
}

// retryWait returns how long a Service leaves a release alone after its failedRounds-th failed
// round. It never grows past a week, so a good release that failed for a temporary reason, such as
// a database outage, is installed in the end.
func retryWait(failedRounds int) time.Duration {
	const day = 24 * time.Hour

	switch failedRounds {
	case 1:
		return day
	case 2:
		return 2 * day
	case 3:
		return 4 * day
	default:
		return 7 * day
	}
}
