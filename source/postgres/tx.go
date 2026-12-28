package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// rollbackTimeout bounds a rollback. The rollback runs on a context detached from the caller's,
// so a cancelled caller still rolls back, and this bound keeps an unreachable server from holding
// the caller indefinitely.
const rollbackTimeout = 5 * time.Second

// beginner starts a transaction. *pgxpool.Pool and *pgx.Conn satisfy it.
type beginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// InTx runs fn in a transaction begun on b with opts. It commits when fn returns nil and rolls
// back when fn returns an error or panics. A panic is re-raised with its own value once the
// rollback has run. It retries nothing and uses no savepoints.
//
// It returns the error of a failed begin, fn's error joined with the error of a failed rollback,
// or the error of a failed commit. A failed commit is not followed by a rollback: pgx closes the
// transaction whether or not the commit succeeds, closing a connection left inside it, so a
// rollback would report only pgx.ErrTxClosed. A rollback that fails while a panic is re-raised is logged on the default
// slog logger, since there is no error to join it to.
//
// The rollback runs on ctx without its cancellation, bounded by five seconds, so a transaction
// whose caller has given up is still rolled back rather than left to the server to notice. When ctx
// ended a statement of fn, pgx has closed the connection, which rolls back too: InTx then returns fn's
// error alone, not joined with a rollback that could not be sent.
func InTx(ctx context.Context, b beginner, opts pgx.TxOptions, fn func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := b.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("postgres: begin transaction: %w", err)
	}

	// returned is false while fn is unwinding a panic or runtime.Goexit; the deferred rollback
	// leaves the panic to propagate untouched, so it keeps its value and its stack.
	returned := false

	defer func() {
		if returned {
			return
		}

		if err := rollback(ctx, tx); err != nil {
			slog.Default().LogAttrs(ctx, slog.LevelError, "postgres: rollback after panic failed",
				rollbackFailureAttr(err),
			)
		}
	}()

	fnErr := fn(ctx, tx)
	returned = true

	if fnErr != nil {
		err := rollback(ctx, tx)
		// pgx closes the connection of a statement ctx cuts short, and the server then rolls back by
		// itself: a rollback with no connection to go out on is no failure beside the cancellation.
		if err == nil || ctx.Err() != nil && pgconn.SafeToRetry(err) {
			return fnErr
		}

		return errors.Join(fnErr, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgres: commit transaction: %w", err)
	}

	return nil
}

// rollbackFailureAttr classifies a failed rollback without its text. A server error's message can
// carry diagnostics a log reader should not see, so the log names the SQLSTATE of a
// *pgconn.PgError, and otherwise the Go type of the innermost error in the chain. The code is
// copied from the wire unchecked, so only a well-formed SQLSTATE is logged; any other value is
// logged as "malformed", since a non-conforming server could put arbitrary text in it.
func rollbackFailureAttr(err error) slog.Attr {
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
		if !isSQLState(pgErr.Code) {
			return slog.String("sqlstate", "malformed")
		}

		return slog.String("sqlstate", pgErr.Code)
	}

	for {
		next := errors.Unwrap(err)
		if next == nil {
			break
		}

		err = next
	}

	return slog.String("error_type", fmt.Sprintf("%T", err))
}

// isSQLState reports whether code is five digits or upper-case ASCII letters, the form of a SQLSTATE.
func isSQLState(code string) bool {
	if len(code) != 5 {
		return false
	}

	for i := range len(code) {
		if c := code[i]; (c < '0' || c > '9') && (c < 'A' || c > 'Z') {
			return false
		}
	}

	return true
}

// rollback rolls tx back on ctx detached from its cancellation and bounded by rollbackTimeout.
func rollback(ctx context.Context, tx pgx.Tx) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()

	if err := tx.Rollback(ctx); err != nil {
		return fmt.Errorf("postgres: roll back transaction: %w", err)
	}

	return nil
}
