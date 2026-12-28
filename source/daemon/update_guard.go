package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"go.vipengele.org/commons/logging"
)

// UpdateGuard judges each boot of a self-updating binary and confirms the update it runs once the
// run has proved itself. *selfupdate.Machine of go.vipengele.org/daemon/selfupdate is one; the
// interface keeps this package from importing it.
type UpdateGuard interface {
	// Boot judges the boot of the running build, before any member of a Host starts but the few
	// UseUpdateGuard names, and reports whether the update it belongs to is rolled
	// back, in which case the process exits so the restored binary is started. An error with false
	// means the boot could not be judged. An error with true means the rollback took place and only
	// its record failed to be stored.
	Boot(ctx context.Context) (bool, error)

	// Confirm records the update the running build belongs to as good. With no update pending it
	// does nothing. An error that matches ErrBackupKept means that the update is confirmed and only the
	// backup of the previous binary was not removed.
	Confirm(ctx context.Context) error

	// UncountBoot takes back the attempt Boot counted for this boot, which ends with the build neither
	// proved nor failed. With no update pending for the running build it does nothing. It is called at
	// most once, after a Boot that returned false and no error.
	UncountBoot(ctx context.Context) error
}

// The messages of the records about the update guard of UseUpdateGuard, both
// with no "member" and the error under "err": msgUpdateRollbackUnrecorded at Warn for a rollback
// whose record Boot failed to store, which the next boot of the restored build records,
// msgUpdateConfirmFailed at Error for a Confirm that failed, which leaves the update pending, so
// the next boot counts another attempt, msgUpdateBackupKept at Warn for a Confirm whose error matches
// ErrBackupKept, and msgUpdateUncountFailed at Error for an UncountBoot that failed, which leaves the
// attempt counted.
const (
	msgUpdateRollbackUnrecorded = "update rollback not recorded"
	msgUpdateConfirmFailed      = "update confirm failed"
	msgUpdateBackupKept         = "update confirmed, backup not removed"
	msgUpdateUncountFailed      = "update boot attempt not taken back"
)

// bootUpdate runs the Boot of g and returns the error that keeps everything after it from starting:
// Boot's own error when the boot could not be judged, and an error wrapping ErrRestartRequired when
// the update was rolled back. The error of a rollback whose record was not stored is logged and left
// out of the result, which RestartRequested would otherwise not report as a restart.
func bootUpdate(ctx context.Context, g UpdateGuard, log *logging.Logger) error {
	rolledBack, err := g.Boot(ctx)
	if !rolledBack {
		if err != nil {
			return fmt.Errorf("daemon: update guard boot: %w", err)
		}
		return nil
	}
	if err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, msgUpdateRollbackUnrecorded, slog.Any("err", err))
	}
	return fmt.Errorf("daemon: update guard rolled the update back: %w", ErrRestartRequired)
}

// confirmUpdate runs the Confirm of g and logs its error, which never ends the run.
func confirmUpdate(ctx context.Context, g UpdateGuard, log *logging.Logger) {
	switch err := g.Confirm(ctx); {
	case errors.Is(err, ErrBackupKept):
		log.LogAttrs(ctx, slog.LevelWarn, msgUpdateBackupKept, slog.Any("err", err))
	case err != nil:
		log.LogAttrs(ctx, slog.LevelError, msgUpdateConfirmFailed, slog.Any("err", err))
	}
}

// uncountBoot runs the UncountBoot of g and logs its error, which never becomes one of the run.
func uncountBoot(ctx context.Context, g UpdateGuard, log *logging.Logger) {
	if err := g.UncountBoot(ctx); err != nil {
		log.LogAttrs(ctx, slog.LevelError, msgUpdateUncountFailed, slog.Any("err", err))
	}
}
