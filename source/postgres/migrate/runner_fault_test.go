package migrate

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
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
		{sql: "pg_namespace", want: "look up the owner of schema"},
		{sql: "pg_trigger", want: "look up the triggers on the ledger"},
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
	r.conn.Tracer = failOn("pg_advisory_lock($1")

	if _, err := r.Migrate(ctx); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "wait for the migration lock") {
		t.Fatalf("Migrate: got %v, want a failed wait for the lock", err)
	}
}

// A failing RESET search_path before a Migration, or a failing ledger INSERT after it, fails that
// Migration and leaves it unrecorded, run in a transaction or not.
func TestMigrationFailsWhenTheRunnersStatementAroundItFails(t *testing.T) {
	t.Parallel()

	for _, sql := range []string{"RESET search_path", "INSERT INTO"} {
		for _, body := range []string{"CREATE TABLE {s}.a (id int);", "-- migrate:no-transaction\nCREATE TABLE {s}.a (id int);"} {
			cfg, schema := database(t)
			r := runner(t, cfg, schema, files(schema, map[string]string{"001_a.sql": body}))
			r.conn.Tracer = failOn(sql)

			_, err := r.Migrate(t.Context())

			var me *MigrationError
			if !errors.As(err, &me) || me.Version != 1 || !errors.Is(err, context.Canceled) {
				t.Fatalf("Migrate of %q failing %s: got %v, want a *MigrationError for 1_a", body, sql, err)
			}

			if got := ledgerVersions(t, dial(t.Context(), t, cfg), schema); len(got) != 0 {
				t.Fatalf("ledger holds %v, want nothing", got)
			}
		}
	}
}

// pauseNotice is the notice on which a test's connection stops reading for a second, long enough
// for the server to end an idle session.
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
		r.conn.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
			if n.Message == pauseNotice {
				time.Sleep(time.Second)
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
