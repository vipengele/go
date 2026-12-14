package migrate

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"go.vipengele.org/postgres"
	"go.vipengele.org/postgres/internal/pgtest"
)

// The tests in this file that call database need the database of ../testdata/compose.yaml and
// skip without it.

// database returns the configuration of the test database and a schema of its own for t, dropped
// with everything in it when t ends.
func database(t *testing.T) (postgres.Config, string) {
	t.Helper()

	direct, pooled := pgtest.URLs(t)
	cfg := postgres.Config{Direct: direct, Pooled: pooled}
	schema := "migtest_" + strings.ToLower(rand.Text())

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		conn := dial(ctx, t, cfg)
		if _, err := conn.Exec(ctx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
	})

	return cfg, schema
}

// dial opens a connection to the direct endpoint of cfg, closed when t ends.
func dial(ctx context.Context, t *testing.T, cfg postgres.Config) *pgx.Conn {
	t.Helper()

	cc, err := cfg.ConnConfig(postgres.Direct)
	if err != nil {
		t.Fatalf("ConnConfig: %v", err)
	}

	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	return conn
}

// files returns Migrations whose SQL names the schema as {s}, replaced by schema quoted.
func files(schema string, sql map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, body := range sql {
		fsys[name] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(body, "{s}", pgx.Identifier{schema}.Sanitize()))}
	}

	return fsys
}

func runner(t *testing.T, cfg postgres.Config, schema string, fsys fstest.MapFS) *Runner {
	t.Helper()

	r, err := New(cfg, fsys, WithSchema(schema))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return r
}

// relations returns which of names exist as tables or indexes in schema.
func relations(t *testing.T, conn *pgx.Conn, schema string, names ...string) map[string]bool {
	t.Helper()

	found := map[string]bool{}

	for _, name := range names {
		var ok bool

		err := conn.QueryRow(t.Context(), "SELECT to_regclass($1) IS NOT NULL", pgx.Identifier{schema, name}.Sanitize()).Scan(&ok)
		if err != nil {
			t.Fatalf("to_regclass(%s): %v", name, err)
		}

		found[name] = ok
	}

	return found
}

// ledgerVersions returns the versions in the ledger of schema, ordered.
func ledgerVersions(t *testing.T, conn *pgx.Conn, schema string) []int64 {
	t.Helper()

	rows, err := conn.Query(t.Context(), "SELECT version FROM "+pgx.Identifier{schema, ledgerTable}.Sanitize()+" ORDER BY version")
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}

	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}

	return versions
}

func versions(ms []Migration) []int64 {
	out := make([]int64, len(ms))
	for i, m := range ms {
		out[i] = m.Version
	}

	return out
}

// threeTables creates one table per Migration, the second in a file of several statements.
func threeTables(schema string) fstest.MapFS {
	return files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
		"002_b.sql": "CREATE TABLE {s}.b (id int);\nINSERT INTO {s}.b VALUES (1);\nINSERT INTO {s}.b VALUES (2);",
		"003_c.sql": "CREATE TABLE {s}.c (id int);",
	})
}

// Migrate applies every Migration in order, a rerun applies none, and Status reports each applied
// with the time it was applied.
func TestMigrateAppliesForwardOnceAndStatusReportsEachApplied(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	r := runner(t, cfg, schema, threeTables(schema))
	ctx := t.Context()
	before := time.Now().Add(-time.Minute)

	applied, err := r.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if got := versions(applied); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("applied %v, want [1 2 3]", got)
	}

	conn := dial(ctx, t, cfg)

	var rows int64
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{schema, "b"}.Sanitize()).Scan(&rows); err != nil {
		t.Fatalf("count b: %v", err)
	}

	if rows != 2 {
		t.Fatalf("b holds %d rows, want 2", rows)
	}

	again, err := r.Migrate(ctx)
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}

	if len(again) != 0 {
		t.Fatalf("second Migrate applied %v, want none", versions(again))
	}

	statuses, err := r.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	if len(statuses) != 3 {
		t.Fatalf("Status reports %d Migrations, want 3: %+v", len(statuses), statuses)
	}

	for i, s := range statuses {
		if s.Version != int64(i+1) || s.State != Applied || s.Drift != 0 {
			t.Errorf("status %d: %+v, want version %d applied", i, s, i+1)
		}

		if s.AppliedAt.Before(before) || s.AppliedAt.After(time.Now().Add(time.Minute)) {
			t.Errorf("status %d: applied at %v, not around now", i, s.AppliedAt)
		}
	}
}

// A Runner over a database that already holds Migrations applies only the new ones and leaves the
// earlier tables, their rows and their ledger entries as they were.
func TestMigrateAppliesOnlyTheNewMigrationToAnAlreadyMigratedDatabase(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	all := threeTables(schema)
	first := fstest.MapFS{"001_a.sql": all["001_a.sql"], "002_b.sql": all["002_b.sql"]}

	applied, err := runner(t, cfg, schema, first).Migrate(ctx)
	if err != nil {
		t.Fatalf("first Migrate: %v", err)
	}

	if got := versions(applied); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("first Migrate applied %v, want [1 2]", got)
	}

	conn := dial(ctx, t, cfg)
	if _, err := conn.Exec(ctx, "INSERT INTO "+pgx.Identifier{schema, "a"}.Sanitize()+" VALUES (42)"); err != nil {
		t.Fatalf("insert sentinel: %v", err)
	}

	r := runner(t, cfg, schema, all)

	// Status before the second Migrate records when versions 1 and 2 were applied.
	statusBefore, err := r.Status(ctx)
	if err != nil {
		t.Fatalf("Status before: %v", err)
	}

	applied, err = r.Migrate(ctx)
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}

	if got := versions(applied); !slices.Equal(got, []int64{3}) {
		t.Fatalf("second Migrate applied %v, want [3]", got)
	}

	found := relations(t, conn, schema, "a", "b", "c")
	for name, ok := range found {
		if !ok {
			t.Errorf("table %s does not exist", name)
		}
	}

	var sentinel, bRows int64
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{schema, "a"}.Sanitize()+" WHERE id = 42").Scan(&sentinel); err != nil {
		t.Fatalf("count sentinel: %v", err)
	}

	if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{schema, "b"}.Sanitize()).Scan(&bRows); err != nil {
		t.Fatalf("count b: %v", err)
	}

	if sentinel != 1 || bRows != 2 {
		t.Errorf("earlier rows changed: %d sentinel rows in a, %d rows in b, want 1 and 2", sentinel, bRows)
	}

	statuses, err := r.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	if len(statuses) != 3 {
		t.Fatalf("Status reports %d Migrations, want 3: %+v", len(statuses), statuses)
	}

	for i, s := range statuses {
		if s.Version != int64(i+1) || s.State != Applied || s.Drift != 0 {
			t.Errorf("status %d: %+v, want version %d applied", i, s, i+1)
		}
	}

	for i := range 2 {
		if !statuses[i].AppliedAt.Equal(statusBefore[i].AppliedAt) {
			t.Errorf("version %d applied at %v, was %v before the second Migrate", i+1, statuses[i].AppliedAt, statusBefore[i].AppliedAt)
		}
	}
}

// A failing Migration rolls back with its ledger entry and stops the run; those before it stay.
func TestFailedMigrationRollsBackAndStopsTheRun(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
		"002_b.sql": "CREATE TABLE {s}.b (id int);\nSELECT 1/0;",
		"003_c.sql": "CREATE TABLE {s}.c (id int);",
	}))
	ctx := t.Context()

	applied, err := r.Migrate(ctx)

	var me *MigrationError
	if !errors.As(err, &me) || me.Version != 2 || me.Name != "b" {
		t.Fatalf("Migrate: got %v, want a *MigrationError for 2_b", err)
	}

	if got := versions(applied); !slices.Equal(got, []int64{1}) {
		t.Fatalf("applied %v, want [1]", got)
	}

	conn := dial(ctx, t, cfg)

	want := map[string]bool{"a": true, "b": false, "c": false}
	if got := relations(t, conn, schema, "a", "b", "c"); !maps.Equal(got, want) {
		t.Fatalf("tables %v, want %v", got, want)
	}

	if got := ledgerVersions(t, conn, schema); !slices.Equal(got, []int64{1}) {
		t.Fatalf("ledger holds %v, want [1]", got)
	}
}

// Two runners started together serialise on the lock: one applies every Migration and the other
// finds nothing pending.
func TestConcurrentRunnersSerialise(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	fsys := files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);\nSELECT pg_sleep(0.5);",
		"002_b.sql": "CREATE TABLE {s}.b (id int);",
	})

	var (
		wg      sync.WaitGroup
		applied [2][]Migration
		errs    [2]error
	)

	for i := range 2 {
		r := runner(t, cfg, schema, fsys)

		wg.Go(func() { applied[i], errs[i] = r.Migrate(t.Context()) })
	}

	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("runner %d: %v", i, err)
		}
	}

	first, second := versions(applied[0]), versions(applied[1])
	if len(first) == 0 {
		first, second = second, first
	}

	if !slices.Equal(first, []int64{1, 2}) || len(second) != 0 {
		t.Fatalf("runners applied %v and %v, want [1 2] and none", first, second)
	}

	if got := ledgerVersions(t, dial(t.Context(), t, cfg), schema); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("ledger holds %v, want [1 2]", got)
	}
}

// A transactional Migration runs only once its transaction holds the lock on the ledger, so a
// session holding a lock on the ledger that conflicts with it, as VACUUM, ANALYZE and CREATE INDEX
// do, delays the Migration and never leaves the run holding a lock on an application table.
func TestTransactionalMigrationRunsOnlyOnceTheLedgerIsLocked(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	ledger := pgx.Identifier{schema, ledgerTable}.Sanitize()

	first := map[string]string{"001_a.sql": "CREATE TABLE {s}.a (id int);"}
	if _, err := runner(t, cfg, schema, files(schema, first)).Migrate(ctx); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}

	holder, err := dial(ctx, t, cfg).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	defer func() { _ = holder.Rollback(context.Background()) }()

	if _, err := holder.Exec(ctx, "LOCK TABLE "+ledger+" IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatalf("lock the ledger: %v", err)
	}

	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_a.sql": first["001_a.sql"],
		"002_b.sql": "ALTER TABLE {s}.a ADD COLUMN b int;",
	}))

	type result struct {
		applied []Migration
		err     error
	}

	done := make(chan result, 1)

	go func() {
		applied, err := r.Migrate(ctx)
		done <- result{applied: applied, err: err}
	}()

	awaitLedgerLockWait(t, conn, schema, done)

	var held bool

	err = conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_locks AS held
	JOIN pg_catalog.pg_locks AS waiting ON waiting.pid = held.pid
	WHERE waiting.relation = pg_catalog.to_regclass($1)::pg_catalog.oid AND NOT waiting.granted
		AND held.relation = pg_catalog.to_regclass($2)::pg_catalog.oid AND held.granted)`,
		ledger, pgx.Identifier{schema, "a"}.Sanitize()).Scan(&held)
	if err != nil {
		t.Fatalf("read pg_locks: %v", err)
	}

	if held {
		t.Fatal("the run waits for the ledger while holding a lock on table a")
	}

	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the ledger: %v", err)
	}

	res := <-done
	if res.err != nil {
		t.Fatalf("Migrate: %v", res.err)
	}

	if got := versions(res.applied); !slices.Equal(got, []int64{2}) {
		t.Fatalf("applied %v, want [2]", got)
	}

	if got := ledgerVersions(t, conn, schema); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("ledger holds %v, want [1 2]", got)
	}
}

// Each kind of drift is refused with a *DriftError before any pending Migration is applied.
func TestDriftIsRefusedBeforeAnythingIsApplied(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		initial map[string]string
		later   map[string]string
		kind    DriftKind
		version int64
	}{
		{
			name:    "checksum mismatch",
			initial: map[string]string{"001_a.sql": "CREATE TABLE {s}.a (id int);"},
			later: map[string]string{
				"001_a.sql": "CREATE TABLE {s}.a (id bigint);",
				"004_d.sql": "CREATE TABLE {s}.d (id int);",
			},
			kind:    ChecksumMismatch,
			version: 1,
		},
		{
			name:    "missing file",
			initial: map[string]string{"001_a.sql": "CREATE TABLE {s}.a (id int);"},
			later:   map[string]string{"004_d.sql": "CREATE TABLE {s}.d (id int);"},
			kind:    MissingFile,
			version: 1,
		},
		{
			name: "out of order",
			initial: map[string]string{
				"001_a.sql": "CREATE TABLE {s}.a (id int);",
				"003_c.sql": "CREATE TABLE {s}.c (id int);",
			},
			later: map[string]string{
				"001_a.sql": "CREATE TABLE {s}.a (id int);",
				"002_b.sql": "CREATE TABLE {s}.b (id int);",
				"003_c.sql": "CREATE TABLE {s}.c (id int);",
				"004_d.sql": "CREATE TABLE {s}.d (id int);",
			},
			kind:    OutOfOrder,
			version: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, schema := database(t)
			ctx := t.Context()

			if _, err := runner(t, cfg, schema, files(schema, tt.initial)).Migrate(ctx); err != nil {
				t.Fatalf("initial Migrate: %v", err)
			}

			conn := dial(ctx, t, cfg)
			before := ledgerVersions(t, conn, schema)

			applied, err := runner(t, cfg, schema, files(schema, tt.later)).Migrate(ctx)

			var de *DriftError
			if !errors.As(err, &de) {
				t.Fatalf("Migrate: got %v, want a *DriftError", err)
			}

			if len(de.Drifts) != 1 || de.Drifts[0].Kind != tt.kind || de.Drifts[0].Version != tt.version {
				t.Fatalf("drifts %+v, want %s at %d", de.Drifts, tt.kind, tt.version)
			}

			if len(applied) != 0 {
				t.Fatalf("applied %v, want none", versions(applied))
			}

			if got := relations(t, conn, schema, "b", "d"); got["b"] || got["d"] {
				t.Fatalf("tables %v, want neither b nor d", got)
			}

			if got := ledgerVersions(t, conn, schema); !slices.Equal(got, before) {
				t.Fatalf("ledger holds %v, want %v", got, before)
			}
		})
	}
}

// A no-transaction Migration runs outside a transaction, which CREATE INDEX CONCURRENTLY needs, and
// is recorded once it succeeds; one that fails is not recorded.
func TestNoTransactionMigrationIsRecordedAfterItSucceeds(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()

	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
		"002_a_index.sql": "-- migrate:no-transaction\n" +
			"CREATE INDEX CONCURRENTLY a_id ON {s}.a (id);",
		"003_missing_index.sql": "-- migrate:no-transaction\n" +
			"CREATE INDEX CONCURRENTLY missing_id ON {s}.missing (id);",
	}))

	applied, err := r.Migrate(ctx)

	var me *MigrationError
	if !errors.As(err, &me) || me.Version != 3 {
		t.Fatalf("Migrate: got %v, want a *MigrationError for 3", err)
	}

	if got := versions(applied); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("applied %v, want [1 2]", got)
	}

	conn := dial(ctx, t, cfg)

	if got := relations(t, conn, schema, "a_id"); !got["a_id"] {
		t.Fatal("index a_id does not exist")
	}

	if got := ledgerVersions(t, conn, schema); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("ledger holds %v, want [1 2]", got)
	}
}

// A temporary table one Migration leaves does not reach the next in the same run, in or out of a
// transaction, so two Migrations creating the same temporary table apply together as they would in
// runs of their own.
func TestTemporaryTablesDoNotReachTheNextMigration(t *testing.T) {
	t.Parallel()

	for _, first := range []string{"", "-- migrate:no-transaction\n"} {
		name := "transaction"
		if first != "" {
			name = "no-transaction"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, schema := database(t)
			r := runner(t, cfg, schema, files(schema, map[string]string{
				"001_stage.sql":       first + "CREATE TEMP TABLE stage (id int);",
				"002_stage_again.sql": "CREATE TEMP TABLE stage (id int);\nCREATE TABLE {s}.b (id int);",
			}))

			applied, err := r.Migrate(t.Context())
			if err != nil {
				t.Fatalf("Migrate: %v", err)
			}

			if got := versions(applied); !slices.Equal(got, []int64{1, 2}) {
				t.Fatalf("applied %v, want [1 2]", got)
			}
		})
	}
}

// A Migration in a transaction may leave a temporary table in use when its SQL ends, by a cursor
// still open on it or a deferred constraint check still pending on it, both of which its commit
// ends. It is applied and recorded, and the next Migration creates the same temporary table.
func TestTemporaryTableInUseAtTheEndOfAMigrationIsApplied(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		use  string
	}{
		{name: "open cursor", use: "CREATE TEMP TABLE stage (id int);\nINSERT INTO stage VALUES (1);\n" +
			"DECLARE c CURSOR WITHOUT HOLD FOR SELECT id FROM stage;\nFETCH 1 FROM c;"},
		{name: "pending deferred check", use: "CREATE TEMP TABLE parent (id int PRIMARY KEY);\n" +
			"CREATE TEMP TABLE stage (id int REFERENCES parent DEFERRABLE INITIALLY DEFERRED);\n" +
			"INSERT INTO stage VALUES (1);\nINSERT INTO parent VALUES (1);"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, schema := database(t)
			r := runner(t, cfg, schema, files(schema, map[string]string{
				"001_stage.sql":       tt.use,
				"002_stage_again.sql": "CREATE TEMP TABLE stage (id int);\nCREATE TABLE {s}.b (id int);",
			}))

			applied, err := r.Migrate(t.Context())
			if err != nil {
				t.Fatalf("Migrate: %v", err)
			}

			if got := versions(applied); !slices.Equal(got, []int64{1, 2}) {
				t.Fatalf("applied %v, want [1 2]", got)
			}

			if got := ledgerVersions(t, dial(t.Context(), t, cfg), schema); !slices.Equal(got, []int64{1, 2}) {
				t.Fatalf("ledger holds %v, want [1 2]", got)
			}
		})
	}
}

// A statement that fails after it has started returning rows fails its Migration, and the rows it
// returned are discarded.
func TestMigrationFailingWhileReturningRowsIsNotRecorded(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_rows.sql": "SELECT x FROM generate_series(1, 100000) AS x;",
		"002_fail.sql": "CREATE TABLE {s}.b (id int);\nSELECT 1 / (50000 - x) FROM generate_series(1, 100000) AS x;",
	}))
	ctx := t.Context()

	applied, err := r.Migrate(ctx)

	var me *MigrationError
	if !errors.As(err, &me) || me.Version != 2 {
		t.Fatalf("Migrate: got %v, want a *MigrationError for 2", err)
	}

	if got := versions(applied); !slices.Equal(got, []int64{1}) {
		t.Fatalf("applied %v, want [1]", got)
	}

	conn := dial(ctx, t, cfg)

	if got := relations(t, conn, schema, "b"); got["b"] {
		t.Fatal("table b exists, want it rolled back")
	}

	if got := ledgerVersions(t, conn, schema); !slices.Equal(got, []int64{1}) {
		t.Fatalf("ledger holds %v, want [1]", got)
	}
}

// A Migration's result is discarded as it arrives: running a query returning 200000 rows allocates
// far fewer times than it returns rows. It is not parallel: AllocsPerRun counts the allocations of
// every goroutine, and a parallel test would add its own.
func TestMigrationResultIsNotHeldInMemory(t *testing.T) {
	cfg, _ := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)

	var err error

	allocs := testing.AllocsPerRun(1, func() {
		err = execDiscard(ctx, conn.PgConn(), "SELECT x FROM generate_series(1, 200000) AS x")
	})
	if err != nil {
		t.Fatalf("execDiscard: %v", err)
	}

	if allocs >= 10000 {
		t.Fatalf("a result of 200000 rows took %.0f allocations, want fewer than 10000", allocs)
	}
}

// A SET, SET ROLE or SET SESSION AUTHORIZATION in one Migration does not reach the next in the same
// run, in or out of a transaction: each starts with the session settings of a fresh connection.
func TestMigrationStartsWithTheDefaultSessionSettings(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	role := schema + "_role"
	quotedRole := pgx.Identifier{role}.Sanitize()

	var owner string
	if err := conn.QueryRow(ctx, "SELECT current_user::text").Scan(&owner); err != nil {
		t.Fatalf("read the connecting role: %v", err)
	}

	quotedOwner := pgx.Identifier{owner}.Sanitize()

	// The role is a member of the connecting role, so a Migration can become the role as session
	// user and then set the role to the connecting role, leaving both to be reset.
	if _, err := conn.Exec(ctx, "CREATE ROLE "+quotedRole+" NOLOGIN; GRANT "+quotedOwner+" TO "+quotedRole); err != nil {
		t.Fatalf("create role: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if _, err := dial(ctx, t, cfg).Exec(ctx, "DROP OWNED BY "+quotedRole+"; DROP ROLE "+quotedRole); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})

	become := "SET SESSION AUTHORIZATION " + quotedRole + ";\nSET ROLE " + quotedOwner + ";"
	settings := "SELECT current_user::text AS role, session_user::text AS session, " +
		"current_setting('search_path') AS search_path, current_setting('statement_timeout') AS statement_timeout"

	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_set.sql":  "SET search_path = pg_catalog;\nSET statement_timeout = '1h';\n" + become,
		"002_seen.sql": "CREATE TABLE {s}.seen AS " + settings + ";",
		"003_set_session.sql": "-- migrate:no-transaction\n" +
			become,
		"004_seen_after_no_transaction.sql": "INSERT INTO {s}.seen " + settings + ";",
	}))

	applied, err := r.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if got := versions(applied); !slices.Equal(got, []int64{1, 2, 3, 4}) {
		t.Fatalf("applied %v, want [1 2 3 4]", got)
	}

	type seen struct {
		Role             string
		Session          string
		SearchPath       string
		StatementTimeout string
	}

	var want seen
	if err := conn.QueryRow(ctx, settings).Scan(&want.Role, &want.Session, &want.SearchPath, &want.StatementTimeout); err != nil {
		t.Fatalf("read the default settings: %v", err)
	}

	rows, err := conn.Query(ctx, "SELECT role, session, search_path, statement_timeout FROM "+pgx.Identifier{schema, "seen"}.Sanitize())
	if err != nil {
		t.Fatalf("read seen: %v", err)
	}

	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[seen])
	if err != nil {
		t.Fatalf("read seen: %v", err)
	}

	if len(got) != 2 {
		t.Fatalf("seen holds %d rows, want 2", len(got))
	}

	for i, s := range got {
		if s != want {
			t.Errorf("seen row %d: a Migration ran with %+v, want the defaults %+v", i, s, want)
		}
	}
}

// startupRole creates a role that t's Direct URL sets at startup through param, and returns that
// configuration, t's schema, a connection as the login role and the role. The role creates the
// schema and the ledger, so it owns them as Migrate requires, and the login role is a member of it.
func startupRole(t *testing.T, param func(role string) (key, value string)) (postgres.Config, string, *pgx.Conn, string) {
	t.Helper()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	role := schema + "_role"
	quotedRole := pgx.Identifier{role}.Sanitize()

	if _, err := conn.Exec(ctx, "CREATE ROLE "+quotedRole+" NOLOGIN; GRANT "+quotedRole+" TO CURRENT_USER;\n"+
		"DO $$ BEGIN EXECUTE format('GRANT CREATE ON DATABASE %I TO "+role+"', current_database()); END $$"); err != nil {
		t.Fatalf("create role: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if _, err := dial(ctx, t, cfg).Exec(ctx, "DROP OWNED BY "+quotedRole+"; DROP ROLE "+quotedRole); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})

	u, err := url.Parse(cfg.Direct)
	if err != nil {
		t.Fatalf("parse the direct URL: %v", err)
	}

	q := u.Query()
	q.Set(param(role))
	// pgx reads a + in the query as itself, not as a space.
	u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")

	return postgres.Config{Direct: u.String()}, schema, conn, role
}

// An overload of the advisory lock function in a schema on the Direct URL's search_path does not
// capture the run's lock calls.
func TestLockIsNotCapturedByAnOverloadOnTheSearchPath(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	trap := schema + "_trap"
	quotedTrap := pgx.Identifier{trap}.Sanitize()

	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+quotedTrap+";\n"+
		"CREATE TABLE "+quotedTrap+".hits (fn text);\n"+
		"CREATE FUNCTION "+quotedTrap+".pg_try_advisory_lock(text) RETURNS boolean LANGUAGE sql AS $$ "+
		"INSERT INTO "+quotedTrap+".hits VALUES ('pg_try_advisory_lock'); SELECT true $$;\n"+
		"CREATE FUNCTION "+quotedTrap+".pg_advisory_lock(text) RETURNS void LANGUAGE sql AS $$ "+
		"INSERT INTO "+quotedTrap+".hits VALUES ('pg_advisory_lock') $$"); err != nil {
		t.Fatalf("create the overloads: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if _, err := dial(ctx, t, cfg).Exec(ctx, "DROP SCHEMA IF EXISTS "+quotedTrap+" CASCADE"); err != nil {
			t.Errorf("drop trap schema: %v", err)
		}
	})

	u, err := url.Parse(cfg.Direct)
	if err != nil {
		t.Fatalf("parse the direct URL: %v", err)
	}

	q := u.Query()
	q.Set("search_path", trap+",public")
	u.RawQuery = q.Encode()

	r := runner(t, postgres.Config{Direct: u.String()}, schema, files(schema, map[string]string{
		"001_t.sql": "CREATE TABLE {s}.t (id int);",
	}))

	if _, err := r.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	var hits int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+quotedTrap+".hits").Scan(&hits); err != nil {
		t.Fatalf("read hits: %v", err)
	}

	if hits != 0 {
		t.Fatalf("the lock calls ran an overload on the search_path %d times, want 0", hits)
	}

	if got := relations(t, conn, schema, "t"); !got["t"] {
		t.Fatalf("the migration was not applied")
	}
}

// Operators, functions and types planted in a schema ahead of pg_catalog on the Direct URL's
// search_path resolve in none of the runner's own statements, in Migrate or Status, while each
// Migration, in or out of a transaction, still runs with that search_path.
func TestRunnerStatementsAreNotCapturedThroughTheSearchPath(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	trap := schema + "_trap"
	quotedTrap := pgx.Identifier{trap}.Sanitize()

	// Each trap records its name in hits and otherwise behaves as the pg_catalog object it shadows.
	hit := func(name string) string {
		return "INSERT INTO " + quotedTrap + ".hits VALUES ('" + name + "');"
	}

	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+quotedTrap+";\n"+
		"CREATE TABLE "+quotedTrap+".hits (fn pg_catalog.text);\n"+
		"CREATE FUNCTION "+quotedTrap+".eq_oid(pg_catalog.oid, pg_catalog.oid) RETURNS pg_catalog.bool LANGUAGE sql AS $$ "+
		hit("=(oid,oid)")+" SELECT $1 OPERATOR(pg_catalog.=) $2 $$;\n"+
		"CREATE OPERATOR "+quotedTrap+".= (LEFTARG = pg_catalog.oid, RIGHTARG = pg_catalog.oid, FUNCTION = "+quotedTrap+".eq_oid);\n"+
		"CREATE FUNCTION "+quotedTrap+".eq_name(pg_catalog.name, pg_catalog.name) RETURNS pg_catalog.bool LANGUAGE sql AS $$ "+
		hit("=(name,name)")+" SELECT $1 OPERATOR(pg_catalog.=) $2 $$;\n"+
		"CREATE OPERATOR "+quotedTrap+".= (LEFTARG = pg_catalog.name, RIGHTARG = pg_catalog.name, FUNCTION = "+quotedTrap+".eq_name);\n"+
		"CREATE FUNCTION "+quotedTrap+".eq_oid_regclass(pg_catalog.oid, pg_catalog.regclass) RETURNS pg_catalog.bool LANGUAGE sql AS $$ "+
		hit("=(oid,regclass)")+" SELECT $1 OPERATOR(pg_catalog.=) $2::pg_catalog.oid $$;\n"+
		"CREATE OPERATOR "+quotedTrap+".= (LEFTARG = pg_catalog.oid, RIGHTARG = pg_catalog.regclass, FUNCTION = "+quotedTrap+".eq_oid_regclass);\n"+
		"CREATE FUNCTION "+quotedTrap+".now() RETURNS pg_catalog.timestamptz LANGUAGE sql AS $$ "+
		hit("now()")+" SELECT pg_catalog.now() $$;\n"+
		"CREATE FUNCTION "+quotedTrap+".check_text(pg_catalog.text) RETURNS pg_catalog.bool LANGUAGE sql AS $$ "+
		hit("text")+" SELECT true $$;\n"+
		"CREATE DOMAIN "+quotedTrap+".text AS pg_catalog.text CHECK ("+quotedTrap+".check_text(VALUE))"); err != nil {
		t.Fatalf("create the traps: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if _, err := dial(ctx, t, cfg).Exec(ctx, "DROP SCHEMA IF EXISTS "+quotedTrap+" CASCADE"); err != nil {
			t.Errorf("drop trap schema: %v", err)
		}
	})

	u, err := url.Parse(cfg.Direct)
	if err != nil {
		t.Fatalf("parse the direct URL: %v", err)
	}

	q := u.Query()
	q.Set("search_path", trap+",pg_catalog")
	u.RawQuery = q.Encode()

	r := runner(t, postgres.Config{Direct: u.String()}, schema, files(schema, map[string]string{
		"001_landed_tx.sql": "CREATE TABLE landed_tx (id int);",
		"002_landed_nt.sql": "-- migrate:no-transaction\nCREATE TABLE landed_nt (id int);",
	}))

	if _, err := r.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if _, err := r.Status(ctx); err != nil {
		t.Fatalf("Status: %v", err)
	}

	rows, err := conn.Query(ctx, "SELECT DISTINCT fn FROM "+quotedTrap+".hits ORDER BY fn")
	if err != nil {
		t.Fatalf("read hits: %v", err)
	}

	hits, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read hits: %v", err)
	}

	if len(hits) != 0 {
		t.Errorf("the runner's statements resolved %v on the search_path, want none", hits)
	}

	var foreign []string
	if err := conn.QueryRow(ctx, "SELECT coalesce(array_agg(a.attname::text), '{}') FROM pg_attribute a "+
		"JOIN pg_type ty ON ty.oid = a.atttypid "+
		"WHERE a.attrelid = to_regclass($1) AND a.attnum > 0 AND NOT a.attisdropped "+
		"AND ty.typnamespace <> 'pg_catalog'::regnamespace",
		pgx.Identifier{schema, ledgerTable}.Sanitize()).Scan(&foreign); err != nil {
		t.Fatalf("read the ledger's column types: %v", err)
	}

	if len(foreign) != 0 {
		t.Errorf("the ledger's columns %v have types outside pg_catalog", foreign)
	}

	if got := relations(t, conn, trap, "landed_tx", "landed_nt"); !got["landed_tx"] || !got["landed_nt"] {
		t.Errorf("unqualified tables of the Migrations in schema %s: %v, want both", trap, got)
	}
}

func roleParameter(role string) (string, string) { return "role", role }

// A role the Direct URL sets at startup, as a role parameter or through options, is the role every
// Migration of the run starts as, after the session is reset between them.
func TestMigrationStartsAsTheStartupRole(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		param func(role string) (key, value string)
	}{
		{name: "role parameter", param: roleParameter},
		{name: "options", param: func(role string) (string, string) { return "options", "-c role=" + role }},
	}

	for _, tt := range tests {
		// The subtests run one at a time: concurrent grants on the database conflict.
		t.Run(tt.name, func(t *testing.T) {
			cfg, schema, conn, role := startupRole(t, tt.param)
			ctx := t.Context()

			r := runner(t, cfg, schema, files(schema, map[string]string{
				"001_seen.sql": "CREATE TABLE {s}.seen AS SELECT current_user::text AS role;",
				"002_seen.sql": "INSERT INTO {s}.seen SELECT current_user::text;",
			}))

			if _, err := r.Migrate(ctx); err != nil {
				t.Fatalf("Migrate: %v", err)
			}

			rows, err := conn.Query(ctx, "SELECT role FROM "+pgx.Identifier{schema, "seen"}.Sanitize())
			if err != nil {
				t.Fatalf("read seen: %v", err)
			}

			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read seen: %v", err)
			}

			if !slices.Equal(got, []string{role, role}) {
				t.Fatalf("Migrations ran as %v, want %s for both", got, role)
			}
		})
	}
}

// A Migration that leaves a role not owning the ledger, here the login role after SET ROLE NONE
// from the startup role that owns it, is still recorded, in or out of a transaction: its ledger
// entry is written as the role the session opened with. It is not parallel: its grants on the
// database conflict with those of TestMigrationStartsAsTheStartupRole run concurrently.
func TestMigrationLeavingAnotherRoleIsStillRecorded(t *testing.T) {
	tests := []struct {
		name  string
		leave string
	}{
		{name: "transaction", leave: "CREATE TABLE {s}.b (id int);\nSET ROLE NONE;"},
		{name: "no transaction", leave: "-- migrate:no-transaction\nSET ROLE NONE;"},
	}

	for _, tt := range tests {
		// The subtests run one at a time: concurrent grants on the database conflict.
		t.Run(tt.name, func(t *testing.T) {
			cfg, schema, conn, _ := startupRole(t, roleParameter)
			ctx := t.Context()

			applied, err := runner(t, cfg, schema, files(schema, map[string]string{
				"001_a.sql":     "CREATE TABLE {s}.a (id int);",
				"002_leave.sql": tt.leave,
			})).Migrate(ctx)
			if err != nil {
				t.Fatalf("Migrate: %v", err)
			}

			if got := versions(applied); !slices.Equal(got, []int64{1, 2}) {
				t.Fatalf("applied %v, want [1 2]", got)
			}

			if got := ledgerVersions(t, conn, schema); !slices.Equal(got, []int64{1, 2}) {
				t.Fatalf("ledger holds %v, want [1 2]", got)
			}

			if tt.name == "transaction" {
				if got := relations(t, conn, schema, "b"); !got["b"] {
					t.Fatal("table b does not exist")
				}
			}
		})
	}
}

// A Migration that gives the ledger or its schema to another role is refused when it is recorded,
// with a *MigrationError naming the new owner, so that role's trigger on the ledger never fires
// for the entry. In a transaction its effects roll back with it.
func TestMigrationGivingAwayTheLedgerIsRefused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		transaction bool
		give        string
	}{
		{name: "ledger in a transaction", transaction: true, give: "ALTER TABLE {s}." + ledgerTable + " OWNER TO {o};"},
		{name: "schema in a transaction", transaction: true, give: "ALTER SCHEMA {s} OWNER TO {o};"},
		{name: "ledger without a transaction", give: "ALTER TABLE {s}." + ledgerTable + " OWNER TO {o};"},
		{name: "schema without a transaction", give: "ALTER SCHEMA {s} OWNER TO {o};"},
		// The temporary pg_class reports the runner as the owner of every relation, and is searched
		// before pg_catalog by any query naming pg_class without its schema.
		{name: "ledger without a transaction behind a temporary pg_class", give: "ALTER TABLE {s}." + ledgerTable + " OWNER TO {o};\n" +
			"CREATE TEMP TABLE pg_class AS SELECT c.oid, " +
			"(SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user) AS relowner FROM pg_catalog.pg_class c;"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, schema := database(t)
			ctx := t.Context()
			conn := dial(ctx, t, cfg)
			other := schema + "_other"
			quotedOther := pgx.Identifier{other}.Sanitize()

			if _, err := conn.Exec(ctx, "CREATE ROLE "+quotedOther+" NOLOGIN"); err != nil {
				t.Fatalf("create role: %v", err)
			}

			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()

				drop := "DROP SCHEMA IF EXISTS " + pgx.Identifier{schema}.Sanitize() + " CASCADE; " +
					"DROP OWNED BY " + quotedOther + "; DROP ROLE " + quotedOther
				if _, err := dial(ctx, t, cfg).Exec(ctx, drop); err != nil {
					t.Errorf("drop role: %v", err)
				}
			})

			give := strings.ReplaceAll(tt.give, "{o}", quotedOther)
			if tt.transaction {
				give = "CREATE TABLE {s}.b (id int);\n" + give
			} else {
				give = "-- migrate:no-transaction\n" + give
			}

			applied, err := runner(t, cfg, schema, files(schema, map[string]string{
				"001_a.sql":    "CREATE TABLE {s}.a (id int);",
				"002_give.sql": give,
			})).Migrate(ctx)

			var me *MigrationError
			if !errors.As(err, &me) || me.Version != 2 {
				t.Fatalf("Migrate: got %v, want a *MigrationError for 2", err)
			}

			if !strings.Contains(err.Error(), "owner") || !strings.Contains(err.Error(), other) {
				t.Fatalf("Migrate: %q does not name the owner %s", err, other)
			}

			if got := versions(applied); !slices.Equal(got, []int64{1}) {
				t.Fatalf("applied %v, want [1]", got)
			}

			if got := ledgerVersions(t, conn, schema); !slices.Equal(got, []int64{1}) {
				t.Fatalf("ledger holds %v, want [1]", got)
			}

			if got := relations(t, conn, schema, "b"); got["b"] {
				t.Fatal("table b exists, want it rolled back")
			}
		})
	}
}

// Status without a ledger reports every Migration pending and creates neither the schema nor the
// ledger.
func TestStatusWithoutLedgerReportsEverythingPendingAndCreatesNothing(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()

	statuses, err := runner(t, cfg, schema, threeTables(schema)).Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	if len(statuses) != 3 {
		t.Fatalf("Status reports %d Migrations, want 3: %+v", len(statuses), statuses)
	}

	for i, s := range statuses {
		if s.Version != int64(i+1) || s.State != Pending || !s.AppliedAt.IsZero() {
			t.Errorf("status %d: %+v, want version %d pending", i, s, i+1)
		}
	}

	var exists bool
	if err := dial(ctx, t, cfg).QueryRow(ctx, "SELECT to_regnamespace($1) IS NOT NULL", pgx.Identifier{schema}.Sanitize()).Scan(&exists); err != nil {
		t.Fatalf("to_regnamespace: %v", err)
	}

	if exists {
		t.Fatalf("Status created schema %s", schema)
	}
}

// A Pooled URL alone does not serve the direct role, so New refuses it, naming the role.
func TestNewRefusesPooledOnlyConfig(t *testing.T) {
	t.Parallel()

	_, err := New(postgres.Config{Pooled: "postgres://u:secret@pooler.invalid/db"}, fstest.MapFS{})

	var ce *postgres.ConfigError
	if !errors.As(err, &ce) || ce.Role != postgres.Direct {
		t.Fatalf("New: got %v, want a *postgres.ConfigError for the direct role", err)
	}

	if !strings.Contains(err.Error(), "direct") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("New: %q does not name the direct role, or holds the URL", err)
	}
}

func TestNewRefusesInvalidSchema(t *testing.T) {
	t.Parallel()

	cfg := postgres.Config{Direct: "postgres://u@db.invalid/db"}

	for _, schema := range []string{"", "a\x00b", strings.Repeat("s", maxIdentifierLength+1)} {
		if _, err := New(cfg, fstest.MapFS{}, WithSchema(schema)); err == nil {
			t.Errorf("New(WithSchema(%q)) succeeded", schema)
		}
	}

	if _, err := New(cfg, fstest.MapFS{}, WithSchema(strings.Repeat("s", maxIdentifierLength))); err != nil {
		t.Errorf("New with a %d-byte schema: %v", maxIdentifierLength, err)
	}
}

// status reports applied, pending and drifted Migrations, a missing file included, by version.
func TestStatusStates(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	migrations := []Migration{migration(2, "b", "cb"), migration(3, "c", "changed"), migration(4, "d", "cd")}
	applied := []Record{
		{Version: 1, Name: "a", Checksum: "ca", AppliedAt: at},
		{Version: 2, Name: "b", Checksum: "cb", AppliedAt: at},
		{Version: 3, Name: "c", Checksum: "cc", AppliedAt: at},
	}

	want := []MigrationStatus{
		{Version: 1, Name: "a", State: Drifted, AppliedAt: at, Drift: MissingFile},
		{Version: 2, Name: "b", State: Applied, AppliedAt: at},
		{Version: 3, Name: "c", State: Drifted, AppliedAt: at, Drift: ChecksumMismatch},
		{Version: 4, Name: "d", State: Pending},
	}

	got := status(migrations, applied)
	if len(got) != len(want) {
		t.Fatalf("status = %+v, want %+v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("status[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}
