package migrate

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"go.vipengele.org/postgres"
)

// The tests in this file that call database need the database of ../testdata/compose.yaml and
// skip without it.

// failOn is a query tracer that cancels the context of every statement the runner sends through
// pgx whose SQL holds sql, so that statement fails before it reaches the server.
type failOn string

func (f failOn) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, string(f)) {
		return ctx
	}

	ctx, cancel := context.WithCancel(ctx)
	cancel()

	return ctx
}

func (failOn) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// lockTries is a query tracer that counts the advisory lock statements the runner sends and, when
// failSecond is set, cancels the context of the second, the first of the wait for a lock found held.
type lockTries struct {
	started    atomic.Int32
	failSecond bool
}

func (l *lockTries) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	const sql = "advisory_lock("
	if strings.Contains(data.SQL, sql) && l.started.Add(1) == 2 && l.failSecond {
		return failOn(sql).TraceQueryStart(ctx, conn, data)
	}

	return ctx
}

func (*lockTries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// unreachable is a configuration whose direct endpoint refuses every connection.
func unreachable() postgres.Config {
	return postgres.Config{Direct: "postgres://u@127.0.0.1:1/db?connect_timeout=5"}
}

// Migrate and Status fail on a file that is not a Migration, and on a direct endpoint they cannot
// reach, before anything else.
func TestRunFailsOnFilesOrConnection(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	bad, err := New(unreachable(), fstest.MapFS{"x.sql": &fstest.MapFile{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := bad.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "x.sql") {
		t.Errorf("Migrate with x.sql: got %v, want an error naming the file", err)
	}

	if _, err := bad.Status(ctx); err == nil || !strings.Contains(err.Error(), "x.sql") {
		t.Errorf("Status with x.sql: got %v, want an error naming the file", err)
	}

	r, err := New(unreachable(), fstest.MapFS{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := r.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "connect to the direct endpoint") {
		t.Errorf("Migrate: got %v, want a connect error", err)
	}

	if _, err := r.Status(ctx); err == nil || !strings.Contains(err.Error(), "connect to the direct endpoint") {
		t.Errorf("Status: got %v, want a connect error", err)
	}
}

// Each statement of a run that fails stops it with an error saying which step failed, and applies
// nothing.
func TestMigrateStopsOnTheFailingStatement(t *testing.T) {
	t.Parallel()

	tests := []struct {
		sql  string
		want string
	}{
		{sql: "SET search_path", want: "set the search_path"},
		{sql: "pg_try_advisory_lock", want: "take the migration lock"},
		{sql: "CREATE SCHEMA", want: "create schema"},
		{sql: "CREATE TABLE IF NOT EXISTS", want: "create the ledger"},
		{sql: "pg_namespace", want: "look up the ledger table"},
		{sql: "LOCK TABLE", want: "lock the ledger table"},
		{sql: "SELECT version, name", want: "read the ledger"},
	}

	for _, tt := range tests {
		t.Run(tt.sql, func(t *testing.T) {
			t.Parallel()

			cfg, schema := database(t)
			r := runner(t, cfg, schema, threeTables(schema))
			r.conn.Tracer = failOn(tt.sql)

			applied, err := r.Migrate(t.Context())
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Migrate: got %v, want %q from a cancelled statement", err, tt.want)
			}

			if len(applied) != 0 {
				t.Fatalf("Migrate applied %v, want none", versions(applied))
			}
		})
	}
}

// A run waiting for the lock another session holds stops when the wait fails.
func TestMigrateStopsWhenTheLockWaitFails(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()

	holder := dial(ctx, t, cfg)
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey(schema)); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	r := runner(t, cfg, schema, threeTables(schema))
	r.conn.Tracer = &lockTries{failSecond: true}

	if _, err := r.Migrate(ctx); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "wait for the migration lock") {
		t.Fatalf("Migrate: got %v, want a failed wait for the lock", err)
	}
}

// cancelOnWait is a slog handler that calls cancel when the runner logs that it waits for the lock.
type cancelOnWait struct {
	slog.Handler

	cancel context.CancelFunc
}

func (h cancelOnWait) Enabled(context.Context, slog.Level) bool { return true }

func (h cancelOnWait) Handle(_ context.Context, rec slog.Record) error {
	if strings.Contains(rec.Message, "waiting for the migration lock") {
		h.cancel()
	}

	return nil
}

// A run whose context ends while it waits for the lock returns the context's error at once,
// without trying for the lock again.
func TestMigrateStopsWaitingForTheLockWhenItsContextEnds(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)

	holder := dial(t.Context(), t, cfg)
	if _, err := holder.Exec(t.Context(), "SELECT pg_advisory_lock($1)", lockKey(schema)); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	cfg.Logger = slog.New(cancelOnWait{Handler: slog.DiscardHandler, cancel: cancel})
	r := runner(t, cfg, schema, threeTables(schema))
	tries := &lockTries{}
	r.conn.Tracer = tries

	if _, err := r.Migrate(ctx); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "wait for the migration lock") {
		t.Fatalf("Migrate: got %v, want the cancellation from the wait for the lock", err)
	}

	if got := tries.started.Load(); got != 1 {
		t.Fatalf("the run sent %d lock statements, want 1: none after its context ended", got)
	}
}

// A failing RESET search_path before a Migration, or a failing ledger INSERT after it, fails that
// Migration and leaves it unrecorded, run in a transaction or not. The Migration's table is rolled
// back with a failing transaction, and stays only when the Migration ran outside one and its
// INSERT failed.
func TestMigrationFailsWhenTheRunnersStatementAroundItFails(t *testing.T) {
	t.Parallel()

	const body = "CREATE TABLE {s}.a (id int);"

	tests := []struct {
		sql   string
		body  string
		table bool
	}{
		{sql: "RESET search_path", body: body},
		{sql: "RESET search_path", body: "-- migrate:no-transaction\n" + body},
		{sql: "LOCK TABLE", body: body},
		{sql: "LOCK TABLE", body: "-- migrate:no-transaction\n" + body, table: true},
		{sql: "INSERT INTO", body: body},
		{sql: "INSERT INTO", body: "-- migrate:no-transaction\n" + body, table: true},
	}

	for _, tt := range tests {
		cfg, schema := database(t)
		r := runner(t, cfg, schema, files(schema, map[string]string{"001_a.sql": tt.body}))
		r.conn.Tracer = failOn(tt.sql)

		_, err := r.Migrate(t.Context())

		var me *MigrationError
		if !errors.As(err, &me) || me.Version != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("Migrate of %q failing %s: got %v, want a *MigrationError for 1_a", tt.body, tt.sql, err)
		}

		conn := dial(t.Context(), t, cfg)

		if got := ledgerVersions(t, conn, schema); len(got) != 0 {
			t.Fatalf("ledger holds %v, want nothing", got)
		}

		if got := relations(t, conn, schema, "a")["a"]; got != tt.table {
			t.Fatalf("Migrate of %q failing %s: table a exists: %v, want %v", tt.body, tt.sql, got, tt.table)
		}
	}
}

// pauseNotice is the notice on which a test's connection stops reading until the server has ended
// its session, which the Migration sending it sets to end once idle.
const pauseNotice = "pause"

// A Migration after which the session is gone fails when the session is reset, before it is
// recorded, run in a transaction or not.
func TestMigrationFailsWhenTheSessionResetAfterItFails(t *testing.T) {
	t.Parallel()

	for _, body := range []string{
		"DO $$ BEGIN PERFORM pg_catalog.set_config('idle_in_transaction_session_timeout', '100ms', true); RAISE NOTICE '" + pauseNotice + "'; END $$;",
		"-- migrate:no-transaction\nDO $$ BEGIN PERFORM pg_catalog.set_config('idle_session_timeout', '100ms', false); RAISE NOTICE '" + pauseNotice + "'; END $$;",
	} {
		cfg, schema := database(t)
		r := runner(t, cfg, schema, files(schema, map[string]string{"001_a.sql": body}))
		watcher := dial(t.Context(), t, cfg)
		r.conn.OnNotice = func(c *pgconn.PgConn, n *pgconn.Notice) {
			if n.Message == pauseNotice {
				awaitSessionEnd(t, watcher, c.PID())
			}
		}

		_, err := r.Migrate(t.Context())

		var me *MigrationError
		if !errors.As(err, &me) || me.Version != 1 || !strings.Contains(err.Error(), "reset the session settings") {
			t.Fatalf("Migrate of %q: got %v, want a *MigrationError for 1_a from the session reset", body, err)
		}

		if got := ledgerVersions(t, dial(t.Context(), t, cfg), schema); len(got) != 0 {
			t.Fatalf("ledger holds %v, want nothing", got)
		}
	}
}

// awaitSessionEnd polls pg_stat_activity on conn until the backend pid is gone, and fails t when it
// is still there after ten seconds, a stalled query included.
func awaitSessionEnd(t *testing.T, conn *pgx.Conn, pid uint32) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	for {
		var alive bool

		err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_stat_activity WHERE pid = $1)",
			int64(pid)).Scan(&alive)

		switch {
		case ctx.Err() != nil:
			t.Errorf("session %d did not end within ten seconds", pid)

			return
		case err != nil:
			t.Errorf("read pg_stat_activity: %v", err)

			return
		case !alive:
			return
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// cancelOnApplied is a slog handler that calls cancel when the runner logs an applied Migration.
type cancelOnApplied struct {
	cancel context.CancelFunc
}

func (h cancelOnApplied) Enabled(context.Context, slog.Level) bool { return true }

func (h cancelOnApplied) Handle(_ context.Context, rec slog.Record) error {
	if rec.Message == "migrate: applied" {
		h.cancel()
	}

	return nil
}

func (h cancelOnApplied) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h cancelOnApplied) WithGroup(string) slog.Handler { return h }

// A failed session reset between two Migrations stops the run with the first applied.
func TestMigrateStopsWhenTheResetBetweenMigrationsFails(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	cfg.Logger = slog.New(cancelOnApplied{cancel: cancel})
	r := runner(t, cfg, schema, threeTables(schema))

	applied, err := r.Migrate(ctx)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "reset the session settings") {
		t.Fatalf("Migrate: got %v, want a failed session reset", err)
	}

	if got := versions(applied); !slices.Equal(got, []int64{1}) {
		t.Fatalf("applied %v, want [1]", got)
	}

	if got := ledgerVersions(t, dial(t.Context(), t, cfg), schema); !slices.Equal(got, []int64{1}) {
		t.Fatalf("ledger holds %v, want [1]", got)
	}
}

// A ledger row the runner cannot read fails the run and Status.
func TestRunFailsOnAnUnreadableLedgerRow(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	s := pgx.Identifier{schema}.Sanitize()

	_, err := conn.Exec(ctx, "CREATE SCHEMA "+s+"; CREATE TABLE "+s+"."+ledgerTable+
		" (version bigint PRIMARY KEY, name text, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now());"+
		" INSERT INTO "+s+"."+ledgerTable+" (version, checksum) VALUES (1, 'c');")
	if err != nil {
		t.Fatalf("create the ledger: %v", err)
	}

	r := runner(t, cfg, schema, threeTables(schema))

	if _, err := r.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "read the ledger") {
		t.Errorf("Migrate: got %v, want a failed ledger read", err)
	}

	if _, err := r.Status(ctx); err == nil || !strings.Contains(err.Error(), "read the ledger") {
		t.Errorf("Status: got %v, want a failed ledger read", err)
	}
}

// Each statement of Status that fails stops it with an error saying which step failed.
func TestStatusStopsOnTheFailingStatement(t *testing.T) {
	t.Parallel()

	tests := []struct {
		sql  string
		want string
	}{
		{sql: "SET search_path", want: "set the search_path"},
		{sql: "IS NOT NULL", want: "look up the ledger"},
		{sql: "SELECT version, name", want: "read the ledger"},
	}

	for _, tt := range tests {
		t.Run(tt.sql, func(t *testing.T) {
			t.Parallel()

			cfg, schema := database(t)
			r := runner(t, cfg, schema, threeTables(schema))

			if _, err := r.Migrate(t.Context()); err != nil {
				t.Fatalf("Migrate: %v", err)
			}

			r.conn.Tracer = failOn(tt.sql)

			if _, err := r.Status(t.Context()); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Status: got %v, want %q from a cancelled statement", err, tt.want)
			}
		})
	}
}
