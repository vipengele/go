package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// fakeTx records how a transaction ends. Its embedded pgx.Tx is nil, so any method it does not
// override panics, which keeps InTx from calling anything else.
type fakeTx struct {
	pgx.Tx

	commitErr   error
	rollbackErr error

	commits     int
	rollbacks   int
	rollbackCtx context.Context

	// rollbackCtxErr is rollbackCtx.Err() while Rollback runs, and rollbackAt when it ran.
	rollbackCtxErr error
	rollbackAt     time.Time
}

func (f *fakeTx) Commit(context.Context) error {
	f.commits++

	return f.commitErr
}

func (f *fakeTx) Rollback(ctx context.Context) error {
	f.rollbacks++
	f.rollbackCtx = ctx
	f.rollbackCtxErr = ctx.Err()
	f.rollbackAt = time.Now()

	return f.rollbackErr
}

// fakeBeginner returns its transaction, or err.
type fakeBeginner struct {
	tx  *fakeTx
	err error
}

func (f *fakeBeginner) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	if f.err != nil {
		return nil, f.err
	}

	return f.tx, nil
}

// mustPanic runs f and returns the value it panics with, failing the test when it returns.
func mustPanic(t *testing.T, f func()) (v any) {
	t.Helper()

	defer func() { v = recover() }()

	f()
	t.Fatal("did not panic")

	return nil
}

func TestInTxCommitsWhenFnSucceeds(t *testing.T) {
	t.Parallel()

	tx := &fakeTx{}

	err := InTx(t.Context(), &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
		return nil
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}

	if tx.commits != 1 || tx.rollbacks != 0 {
		t.Fatalf("commits %d, rollbacks %d; want 1 and 0", tx.commits, tx.rollbacks)
	}
}

func TestInTxPassesTheTransactionToFn(t *testing.T) {
	t.Parallel()

	tx := &fakeTx{}

	var got pgx.Tx

	err := InTx(t.Context(), &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(_ context.Context, ftx pgx.Tx) error {
		got = ftx

		return nil
	})
	if err != nil {
		t.Fatalf("InTx: %v", err)
	}

	if got != tx {
		t.Fatalf("fn got %v, want the begun transaction", got)
	}
}

func TestInTxRollsBackAndReturnsFnError(t *testing.T) {
	t.Parallel()

	tx := &fakeTx{}
	fnErr := errors.New("fn failed")

	err := InTx(t.Context(), &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
		return fnErr
	})
	if !errors.Is(err, fnErr) {
		t.Fatalf("InTx: %v, want %v", err, fnErr)
	}

	if tx.commits != 0 || tx.rollbacks != 1 {
		t.Fatalf("commits %d, rollbacks %d; want 0 and 1", tx.commits, tx.rollbacks)
	}
}

func TestInTxJoinsAFailedRollbackToFnError(t *testing.T) {
	t.Parallel()

	rbErr := errors.New("rollback failed")
	tx := &fakeTx{rollbackErr: rbErr}
	fnErr := errors.New("fn failed")

	err := InTx(t.Context(), &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
		return fnErr
	})
	if !errors.Is(err, fnErr) || !errors.Is(err, rbErr) {
		t.Fatalf("InTx: %v, want both %v and %v", err, fnErr, rbErr)
	}

	if !strings.Contains(err.Error(), "roll back transaction") {
		t.Fatalf("InTx: %q does not name the rollback", err)
	}
}

// unsentError is a failure pgx reports of a statement it never sent, as on a closed connection.
type unsentError struct{ sent bool }

func (e unsentError) Error() string     { return "conn closed" }
func (e unsentError) SafeToRetry() bool { return !e.sent }

func TestInTxDropsARollbackACancelledTransactionCouldNotSend(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		cancelled bool
		rollback  unsentError
		joined    bool
	}{
		"cancelled, not sent": {true, unsentError{}, false},
		"cancelled, sent":     {true, unsentError{sent: true}, true},
		"live, not sent":      {false, unsentError{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			tx := &fakeTx{rollbackErr: tt.rollback}
			fnErr := fmt.Errorf("query: %w", context.Canceled)

			err := InTx(ctx, &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
				if tt.cancelled {
					cancel()
				}

				return fnErr
			})
			if !errors.Is(err, fnErr) || errors.Is(err, tt.rollback) != tt.joined {
				t.Fatalf("InTx: %v, want %v, joined with the rollback's error: %t", err, fnErr, tt.joined)
			}

			if tx.rollbacks != 1 {
				t.Fatalf("rollbacks %d, want 1", tx.rollbacks)
			}
		})
	}
}

func TestInTxRollsBackAndReraisesAPanic(t *testing.T) {
	t.Parallel()

	tx := &fakeTx{}
	value := &struct{ name string }{name: "boom"}

	got := mustPanic(t, func() {
		_ = InTx(t.Context(), &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
			panic(value)
		})
	})
	if got != value {
		t.Fatalf("panic value %v, want %v", got, value)
	}

	if tx.commits != 0 || tx.rollbacks != 1 {
		t.Fatalf("commits %d, rollbacks %d; want 0 and 1", tx.commits, tx.rollbacks)
	}
}

// TestInTxLogsAFailedRollbackAndReraisesThePanic replaces the default slog logger, so it does
// not run in parallel. The log carries the SQLSTATE or the error type and never the error text,
// which can hold server diagnostics.
func TestInTxLogsAFailedRollbackAndReraisesThePanic(t *testing.T) {
	const diagnostic = "server diagnostic text"

	tests := []struct {
		name        string
		rollbackErr error
		want        string
	}{
		{
			name:        "server error logs its SQLSTATE",
			rollbackErr: &pgconn.PgError{Code: "40001", Message: diagnostic},
			want:        "sqlstate=40001",
		},
		{
			name:        "plain error logs its type",
			rollbackErr: errors.New(diagnostic),
			want:        "error_type=*errors.errorString",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer

			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			tx := &fakeTx{rollbackErr: tt.rollbackErr}

			got := mustPanic(t, func() {
				_ = InTx(t.Context(), &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
					panic("boom")
				})
			})
			if got != "boom" {
				t.Fatalf("panic value %v, want boom", got)
			}

			if tx.rollbacks != 1 {
				t.Fatalf("rollbacks %d, want 1", tx.rollbacks)
			}

			out := buf.String()
			if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, tt.want) {
				t.Fatalf("log %q does not carry %q at ERROR", out, tt.want)
			}

			if strings.Contains(out, diagnostic) {
				t.Fatalf("log %q carries the error text", out)
			}
		})
	}
}

func TestInTxReturnsAFailedBegin(t *testing.T) {
	t.Parallel()

	beginErr := errors.New("begin failed")
	called := false

	err := InTx(t.Context(), &fakeBeginner{err: beginErr}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
		called = true

		return nil
	})
	if !errors.Is(err, beginErr) {
		t.Fatalf("InTx: %v, want %v", err, beginErr)
	}

	if called {
		t.Fatal("fn ran without a transaction")
	}
}

func TestInTxReturnsAFailedCommitWithoutRollingBack(t *testing.T) {
	t.Parallel()

	tx := &fakeTx{commitErr: pgx.ErrTxCommitRollback, rollbackErr: pgx.ErrTxClosed}

	err := InTx(t.Context(), &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
		return nil
	})
	if !errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Fatalf("InTx: %v, want %v", err, pgx.ErrTxCommitRollback)
	}

	if errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("InTx: %v reports the closed transaction", err)
	}

	if !strings.Contains(err.Error(), "commit transaction") {
		t.Fatalf("InTx: %q does not name the commit", err)
	}

	if tx.rollbacks != 0 {
		t.Fatalf("rollbacks %d, want 0", tx.rollbacks)
	}
}

func TestInTxRollsBackWhenTheCallerIsCancelled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	tx := &fakeTx{}
	fnErr := errors.New("fn failed")

	err := InTx(ctx, &fakeBeginner{tx: tx}, pgx.TxOptions{}, func(context.Context, pgx.Tx) error {
		cancel()

		return fnErr
	})
	if !errors.Is(err, fnErr) {
		t.Fatalf("InTx: %v, want %v", err, fnErr)
	}

	if tx.rollbacks != 1 {
		t.Fatalf("rollbacks %d, want 1", tx.rollbacks)
	}

	if ctx.Err() == nil {
		t.Fatal("caller context is not cancelled")
	}

	if tx.rollbackCtxErr != nil {
		t.Fatalf("rollback ran on a done context: %v", tx.rollbackCtxErr)
	}

	deadline, ok := tx.rollbackCtx.Deadline()
	if !ok {
		t.Fatal("rollback context has no deadline")
	}

	if d := deadline.Sub(tx.rollbackAt); d > rollbackTimeout {
		t.Fatalf("rollback deadline %v away when it ran, want at most %v", d, rollbackTimeout)
	}
}

func TestRollbackFailureAttrLogsOnlyAWellFormedSQLState(t *testing.T) {
	t.Parallel()

	const injected = "injected-text"

	tests := []struct {
		name string
		code string
		want string
	}{
		{name: "well-formed digits", code: "40001", want: "sqlstate=40001"},
		{name: "well-formed letters", code: "XX000", want: "sqlstate=XX000"},
		{name: "lower case", code: "4000a", want: "sqlstate=malformed"},
		{name: "too short", code: "4000", want: "sqlstate=malformed"},
		{name: "too long", code: "400011", want: "sqlstate=malformed"},
		{name: "newline", code: "4\nlevel=ERROR " + injected, want: "sqlstate=malformed"},
		{name: "empty", code: "", want: "sqlstate=malformed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			logger := slog.New(slog.NewTextHandler(&buf, nil))
			logger.LogAttrs(t.Context(), slog.LevelError, "x",
				rollbackFailureAttr(fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: tt.code})),
			)

			out := buf.String()
			if !strings.Contains(out, tt.want) {
				t.Fatalf("log %q does not carry %q", out, tt.want)
			}

			if tt.want == "sqlstate=malformed" && (strings.Contains(out, injected) || strings.Count(out, "\n") != 1) {
				t.Fatalf("log %q carries the malformed code", out)
			}
		})
	}
}

func TestIsSQLState(t *testing.T) {
	t.Parallel()

	type testCase struct {
		name string
		code string
		want bool
	}

	tests := []testCase{
		{name: "digits", code: "40001", want: true},
		{name: "letters", code: "ABCDE", want: true},
		{name: "mixed", code: "0A9Z1", want: true},
		{name: "empty", code: "", want: false},
		{name: "four characters", code: "4000", want: false},
		{name: "six characters", code: "400011", want: false},
		{name: "lower case", code: "4000a", want: false},
	}

	// Each byte at and just outside the edge of a range, in each of the five positions.
	edges := []struct {
		char byte
		want bool
	}{
		{'/', false},
		{'0', true},
		{'9', true},
		{':', false},
		{'@', false},
		{'A', true},
		{'Z', true},
		{'[', false},
	}

	for _, edge := range edges {
		for pos := range 5 {
			code := []byte("10A90")
			code[pos] = edge.char
			tests = append(tests, testCase{
				name: fmt.Sprintf("%q at position %d", edge.char, pos),
				code: string(code),
				want: edge.want,
			})
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := isSQLState(tt.code); got != tt.want {
				t.Fatalf("isSQLState(%q) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}
}
