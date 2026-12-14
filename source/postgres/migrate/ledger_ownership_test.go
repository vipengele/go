package migrate

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"go.vipengele.org/postgres"
	"go.vipengele.org/postgres/internal/pgtest"
)

// A schema and ledger owned by a role other than the runner's are refused before any Migration
// runs. Their owner controls the ledger's rows and can plant a trigger on it, and every INSERT into
// the ledger would run that trigger as the migrating role.
func TestMigrateRefusesALedgerOwnedByAnotherRole(t *testing.T) {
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

		// The schema holds the runner's tables as well as the other role's, so it is dropped with
		// CASCADE before the role.
		drop := "DROP SCHEMA IF EXISTS " + pgx.Identifier{schema}.Sanitize() + " CASCADE; " +
			"DROP OWNED BY " + quotedOther + "; DROP ROLE " + quotedOther
		if _, err := dial(ctx, t, cfg).Exec(ctx, drop); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})

	// The other role owns the schema, the ledger, a table recording who inserts into the ledger
	// and the trigger that records it.
	setup := strings.ReplaceAll(`CREATE SCHEMA {s} AUTHORIZATION `+quotedOther+`;
SET ROLE `+quotedOther+`;
CREATE TABLE {s}.`+ledgerTable+` (
	version bigint PRIMARY KEY,
	name text NOT NULL,
	checksum text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE {s}.inserted_by (role text NOT NULL);
CREATE FUNCTION {s}.record_inserter() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO {s}.inserted_by VALUES (current_user);
	RETURN NEW;
END
$$;
CREATE TRIGGER record_inserter BEFORE INSERT ON {s}.`+ledgerTable+`
	FOR EACH ROW EXECUTE FUNCTION {s}.record_inserter();
RESET ROLE;`, "{s}", pgx.Identifier{schema}.Sanitize())

	if _, err := conn.Exec(ctx, setup); err != nil {
		t.Fatalf("set up the other role's ledger: %v", err)
	}

	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
	}))

	_, err := r.Migrate(ctx)

	rows, qerr := conn.Query(ctx, "SELECT role FROM "+pgx.Identifier{schema, "inserted_by"}.Sanitize())
	if qerr != nil {
		t.Fatalf("read inserted_by: %v", qerr)
	}

	inserters, qerr := pgx.CollectRows(rows, pgx.RowTo[string])
	if qerr != nil {
		t.Fatalf("read inserted_by: %v", qerr)
	}

	if len(inserters) != 0 {
		t.Errorf("the other role's trigger ran as %v", inserters)
	}

	if err == nil {
		t.Fatal("Migrate succeeded against a ledger owned by another role, want it refused")
	}

	if !strings.Contains(err.Error(), "owner") || !strings.Contains(err.Error(), other) {
		t.Fatalf("Migrate: %v, want an error naming the ledger's owner", err)
	}
}

// A schema and ledger owned by a role the runner's role is a member of are refused: every other
// member of that role can act as it and plant a trigger that every ledger INSERT runs as the
// migrating role.
func TestMigrateRefusesALedgerOwnedByARoleTheRunnerIsAMemberOf(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	owner := schema + "_owner"
	quotedOwner := pgx.Identifier{owner}.Sanitize()
	quotedSchema := pgx.Identifier{schema}.Sanitize()

	if _, err := conn.Exec(ctx, "CREATE ROLE "+quotedOwner+" NOLOGIN; GRANT "+quotedOwner+" TO current_user"); err != nil {
		t.Fatalf("create role: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		drop := "DROP SCHEMA IF EXISTS " + quotedSchema + " CASCADE; " +
			"DROP OWNED BY " + quotedOwner + "; DROP ROLE " + quotedOwner
		if _, err := dial(ctx, t, cfg).Exec(ctx, drop); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})

	setup := "CREATE SCHEMA " + quotedSchema + " AUTHORIZATION " + quotedOwner + "; SET ROLE " + quotedOwner +
		"; CREATE TABLE " + pgx.Identifier{schema, ledgerTable}.Sanitize() + ` (
	version bigint PRIMARY KEY,
	name text NOT NULL,
	checksum text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now()
); RESET ROLE`
	if _, err := conn.Exec(ctx, setup); err != nil {
		t.Fatalf("set up the owner's ledger: %v", err)
	}

	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
	}))

	_, err := r.Migrate(ctx)
	if err == nil {
		t.Fatal("Migrate succeeded against a ledger owned by a role the runner is a member of, want it refused")
	}

	if !strings.Contains(err.Error(), "owner") || !strings.Contains(err.Error(), owner) {
		t.Fatalf("Migrate: %v, want an error naming the ledger's owner", err)
	}

	if relations(t, conn, schema, "a")["a"] {
		t.Error("Migrate ran a Migration before refusing the ledger")
	}
}

// The public schema, owned by pg_database_owner, is accepted for a runner that owns the database:
// the database's owner is the one member of pg_database_owner. The test creates only the ledger
// table and a uniquely named table in public, drops both, and leaves the schema itself unchanged;
// it is the only test that uses public, so it runs in parallel with the rest.
func TestMigrateAcceptsThePublicSchemaForTheDatabaseOwner(t *testing.T) {
	t.Parallel()

	direct, pooled := pgtest.URLs(t)
	cfg := postgres.Config{Direct: direct, Pooled: pooled}
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	table := "migtest_" + strings.ToLower(rand.Text())

	var publicOwner string

	var ownsDatabase, ledgerExists bool

	err := conn.QueryRow(ctx, `SELECT
	(SELECT nspowner::regrole::text FROM pg_namespace WHERE nspname = 'public'),
	(SELECT datdba FROM pg_database WHERE datname = current_database()) = (SELECT oid FROM pg_roles WHERE rolname = current_user),
	to_regclass($1) IS NOT NULL`, pgx.Identifier{"public", ledgerTable}.Sanitize()).Scan(&publicOwner, &ownsDatabase, &ledgerExists)
	if err != nil {
		t.Fatalf("read the public schema's owner: %v", err)
	}

	if publicOwner != "pg_database_owner" || !ownsDatabase {
		t.Fatalf("public is owned by %s and the test role owns the database: %v; the test needs public owned by "+
			"pg_database_owner and a role that owns the database", publicOwner, ownsDatabase)
	}

	// A ledger already in public belongs to something else, which the cleanup would drop.
	if ledgerExists {
		t.Fatalf("public.%s exists before the test; drop it from the test database to run the test", ledgerTable)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		drop := "DROP TABLE IF EXISTS " + pgx.Identifier{"public", table}.Sanitize() + ", " +
			pgx.Identifier{"public", ledgerTable}.Sanitize()
		if _, err := dial(ctx, t, cfg).Exec(ctx, drop); err != nil {
			t.Errorf("drop tables: %v", err)
		}
	})

	r := runner(t, cfg, "public", fstest.MapFS{
		"001_a.sql": &fstest.MapFile{Data: []byte("CREATE TABLE " + pgx.Identifier{"public", table}.Sanitize() + " (id int);")},
	})

	if _, err := r.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if !relations(t, conn, "public", table)[table] {
		t.Errorf("Migrate did not create public.%s", table)
	}
}

// Status refuses a ledger owned by another role before reading it. A view named like the ledger
// resolves as the ledger, and reading it would run its owner's functions as the caller.
func TestStatusRefusesALedgerOwnedByAnotherRole(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	other := schema + "_other"
	quotedOther := pgx.Identifier{other}.Sanitize()
	quotedSchema := pgx.Identifier{schema}.Sanitize()

	if _, err := conn.Exec(ctx, "CREATE ROLE "+quotedOther+" NOLOGIN"); err != nil {
		t.Fatalf("create role: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		drop := "DROP SCHEMA IF EXISTS " + quotedSchema + " CASCADE; " +
			"DROP OWNED BY " + quotedOther + "; DROP ROLE " + quotedOther
		if _, err := dial(ctx, t, cfg).Exec(ctx, drop); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})

	// The schema is created by the runner's role and the view by the other role, so only the ledger
	// differs in owner. The view's column calls a function that records who reads it.
	setup := strings.ReplaceAll(`CREATE SCHEMA {s};
GRANT USAGE, CREATE ON SCHEMA {s} TO `+quotedOther+`;
CREATE TABLE {s}.read_by (role text NOT NULL);
GRANT INSERT ON {s}.read_by TO `+quotedOther+`;
SET ROLE `+quotedOther+`;
CREATE FUNCTION {s}.record_reader() RETURNS text LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO {s}.read_by VALUES (current_user);
	RETURN 'x';
END
$$;
CREATE VIEW {s}.`+ledgerTable+` AS
	SELECT 1::bigint AS version, {s}.record_reader() AS name, 'x'::text AS checksum, now() AS applied_at;
RESET ROLE;`, "{s}", quotedSchema)

	if _, err := conn.Exec(ctx, setup); err != nil {
		t.Fatalf("set up the other role's ledger: %v", err)
	}

	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
	}))

	_, err := r.Status(ctx)

	rows, qerr := conn.Query(ctx, "SELECT role FROM "+pgx.Identifier{schema, "read_by"}.Sanitize())
	if qerr != nil {
		t.Fatalf("read read_by: %v", qerr)
	}

	readers, qerr := pgx.CollectRows(rows, pgx.RowTo[string])
	if qerr != nil {
		t.Fatalf("read read_by: %v", qerr)
	}

	if len(readers) != 0 {
		t.Errorf("the other role's function ran as %v", readers)
	}

	if err == nil {
		t.Fatal("Status succeeded against a ledger owned by another role, want it refused")
	}

	if !strings.Contains(err.Error(), "owner") || !strings.Contains(err.Error(), other) {
		t.Fatalf("Status: %v, want an error naming the ledger's owner", err)
	}
}

// A schema owned by another role, on which the runner's role may create objects, is refused with
// nothing left in it: the ledger is created and its owner checked in one transaction.
func TestMigrateCreatesNoLedgerInASchemaOwnedByAnotherRole(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	other := schema + "_other"
	quotedOther := pgx.Identifier{other}.Sanitize()
	quotedSchema := pgx.Identifier{schema}.Sanitize()

	if _, err := conn.Exec(ctx, "CREATE ROLE "+quotedOther+" NOLOGIN"); err != nil {
		t.Fatalf("create role: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		drop := "DROP SCHEMA IF EXISTS " + quotedSchema + " CASCADE; " +
			"DROP OWNED BY " + quotedOther + "; DROP ROLE " + quotedOther
		if _, err := dial(ctx, t, cfg).Exec(ctx, drop); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})

	setup := "CREATE SCHEMA " + quotedSchema + " AUTHORIZATION " + quotedOther + "; " +
		"GRANT USAGE, CREATE ON SCHEMA " + quotedSchema + " TO current_user"
	if _, err := conn.Exec(ctx, setup); err != nil {
		t.Fatalf("set up the other role's schema: %v", err)
	}

	r := runner(t, cfg, schema, files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
	}))

	_, err := r.Migrate(ctx)
	if err == nil || !strings.Contains(err.Error(), "owner of schema") || !strings.Contains(err.Error(), other) {
		t.Fatalf("Migrate: got %v, want an error naming the schema's owner", err)
	}

	if got := relations(t, conn, schema, ledgerTable, "a"); got[ledgerTable] || got["a"] {
		t.Fatalf("tables %v, want neither the ledger nor a", got)
	}
}

// A trigger on the ledger, installed by a role the ledger's owner granted TRIGGER, is refused
// before the next Migration is applied or recorded, so it never runs as the migrating role.
func TestMigrateRefusesALedgerCarryingATrigger(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	other := schema + "_other"
	quotedOther := pgx.Identifier{other}.Sanitize()
	quotedSchema := pgx.Identifier{schema}.Sanitize()

	first := map[string]string{"001_a.sql": "CREATE TABLE {s}.a (id int);"}
	if _, err := runner(t, cfg, schema, files(schema, first)).Migrate(ctx); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}

	if _, err := conn.Exec(ctx, "CREATE ROLE "+quotedOther+" NOLOGIN"); err != nil {
		t.Fatalf("create role: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		drop := "DROP SCHEMA IF EXISTS " + quotedSchema + " CASCADE; " +
			"DROP OWNED BY " + quotedOther + "; DROP ROLE " + quotedOther
		if _, err := dial(ctx, t, cfg).Exec(ctx, drop); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})

	setup := strings.ReplaceAll(`CREATE TABLE {s}.inserted_by (role text NOT NULL);
GRANT USAGE, CREATE ON SCHEMA {s} TO `+quotedOther+`;
GRANT INSERT ON {s}.inserted_by TO `+quotedOther+`;
GRANT TRIGGER ON {s}.`+ledgerTable+` TO `+quotedOther+`;
SET ROLE `+quotedOther+`;
CREATE FUNCTION {s}.record_inserter() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO {s}.inserted_by VALUES (current_user);
	RETURN NEW;
END
$$;
CREATE TRIGGER record_inserter BEFORE INSERT ON {s}.`+ledgerTable+`
	FOR EACH ROW EXECUTE FUNCTION {s}.record_inserter();
RESET ROLE;`, "{s}", quotedSchema)

	if _, err := conn.Exec(ctx, setup); err != nil {
		t.Fatalf("set up the other role's trigger: %v", err)
	}

	later := map[string]string{
		"001_a.sql": first["001_a.sql"],
		"002_b.sql": "CREATE TABLE {s}.b (id int);",
	}

	applied, err := runner(t, cfg, schema, files(schema, later)).Migrate(ctx)
	if err == nil || !strings.Contains(err.Error(), "has a trigger") || !strings.Contains(err.Error(), ledgerTable) {
		t.Fatalf("Migrate: got %v, want an error naming the ledger's trigger", err)
	}

	if len(applied) != 0 {
		t.Fatalf("applied %v, want none", versions(applied))
	}

	if relations(t, conn, schema, "b")["b"] {
		t.Error("Migrate applied 2_b before refusing the ledger")
	}

	var inserted int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{schema, "inserted_by"}.Sanitize()).Scan(&inserted); err != nil {
		t.Fatalf("read inserted_by: %v", err)
	}

	if inserted != 0 {
		t.Errorf("the other role's trigger ran %d times", inserted)
	}
}

// A partitioned ledger created ahead of time is refused before any Migration runs: its INSERT fires
// the triggers of the partition the row is routed to, which a check of the ledger alone misses.
func TestMigrateRefusesAPartitionedLedger(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)

	setup := strings.ReplaceAll(`CREATE SCHEMA {s};
CREATE TABLE {s}.`+ledgerTable+` (
	version bigint PRIMARY KEY,
	name text NOT NULL,
	checksum text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now()
) PARTITION BY RANGE (version);
CREATE TABLE {s}.ledger_low PARTITION OF {s}.`+ledgerTable+` FOR VALUES FROM (0) TO (1000);`,
		"{s}", pgx.Identifier{schema}.Sanitize())
	if _, err := conn.Exec(ctx, setup); err != nil {
		t.Fatalf("create the partitioned ledger: %v", err)
	}

	applied, err := runner(t, cfg, schema, files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
	})).Migrate(ctx)
	if err == nil || !strings.Contains(err.Error(), "is not an ordinary table") || !strings.Contains(err.Error(), ledgerTable) {
		t.Fatalf("Migrate: got %v, want the partitioned ledger refused", err)
	}

	if len(applied) != 0 {
		t.Fatalf("applied %v, want none", versions(applied))
	}

	if relations(t, conn, schema, "a")["a"] {
		t.Error("Migrate applied 1_a before refusing the ledger")
	}
}

// A trigger whose creation is still uncommitted when a Migration is recorded holds the record back
// until it commits, and is then refused, in or out of a transaction, so it never runs as the
// migrating role. The runner's sessions default to REPEATABLE READ, under which a snapshot taken
// before the record would not show the trigger.
func TestMigrateRefusesATriggerCommittedWhileRecording(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		first string
		table bool
	}{
		{name: "transaction"},
		{name: "no transaction", first: "-- migrate:no-transaction\n", table: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, schema := database(t)
			ctx := t.Context()
			conn := dial(ctx, t, cfg)
			other := schema + "_other"
			quotedOther := pgx.Identifier{other}.Sanitize()
			quotedSchema := pgx.Identifier{schema}.Sanitize()

			first := map[string]string{"001_a.sql": "CREATE TABLE {s}.a (id int);"}
			if _, err := runner(t, cfg, schema, files(schema, first)).Migrate(ctx); err != nil {
				t.Fatalf("first Migrate: %v", err)
			}

			if _, err := conn.Exec(ctx, "CREATE ROLE "+quotedOther+" NOLOGIN"); err != nil {
				t.Fatalf("create role: %v", err)
			}

			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()

				drop := "DROP SCHEMA IF EXISTS " + quotedSchema + " CASCADE; " +
					"DROP OWNED BY " + quotedOther + "; DROP ROLE " + quotedOther
				if _, err := dial(ctx, t, cfg).Exec(ctx, drop); err != nil {
					t.Errorf("drop role: %v", err)
				}
			})

			grants := strings.ReplaceAll(`CREATE TABLE {s}.inserted_by (role text NOT NULL);
GRANT USAGE, CREATE ON SCHEMA {s} TO `+quotedOther+`;
GRANT INSERT ON {s}.inserted_by TO `+quotedOther+`;
GRANT TRIGGER ON {s}.`+ledgerTable+` TO `+quotedOther+`;`, "{s}", quotedSchema)
			if _, err := conn.Exec(ctx, grants); err != nil {
				t.Fatalf("grant the other role: %v", err)
			}

			// holder creates the trigger in a transaction it commits only once the record waits.
			holder, err := dial(ctx, t, cfg).Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}

			defer func() { _ = holder.Rollback(context.Background()) }()

			trigger := strings.ReplaceAll(`SET LOCAL ROLE `+quotedOther+`;
CREATE FUNCTION {s}.record_inserter() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO {s}.inserted_by VALUES (current_user);
	RETURN NEW;
END
$$;
CREATE TRIGGER record_inserter BEFORE INSERT ON {s}.`+ledgerTable+`
	FOR EACH ROW EXECUTE FUNCTION {s}.record_inserter();`, "{s}", quotedSchema)
			if _, err := holder.Exec(ctx, trigger); err != nil {
				t.Fatalf("create the trigger: %v", err)
			}

			r := runner(t, cfg, schema, files(schema, map[string]string{
				"001_a.sql": first["001_a.sql"],
				"002_b.sql": tt.first + "CREATE TABLE {s}.b (id int);",
			}))
			r.conn.RuntimeParams["default_transaction_isolation"] = "repeatable read"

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

			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit the trigger: %v", err)
			}

			res := <-done
			if res.err == nil || !strings.Contains(res.err.Error(), "has a trigger") {
				t.Fatalf("Migrate: got %v, want an error naming the ledger's trigger", res.err)
			}

			if len(res.applied) != 0 {
				t.Fatalf("applied %v, want none", versions(res.applied))
			}

			if got := ledgerVersions(t, conn, schema); len(got) != 1 || got[0] != 1 {
				t.Fatalf("ledger holds %v, want [1]", got)
			}

			if got := relations(t, conn, schema, "b")["b"]; got != tt.table {
				t.Fatalf("table b exists: %v, want %v", got, tt.table)
			}

			var inserted int
			if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{schema, "inserted_by"}.Sanitize()).Scan(&inserted); err != nil {
				t.Fatalf("read inserted_by: %v", err)
			}

			if inserted != 0 {
				t.Errorf("the other role's trigger ran %d times", inserted)
			}
		})
	}
}

// awaitLedgerLockWait polls pg_locks on conn until some session waits for a lock on the ledger of
// schema, and fails t when the run sends on done first or ten seconds pass.
func awaitLedgerLockWait[T any](t *testing.T, conn *pgx.Conn, schema string, done <-chan T) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	for {
		var waiting bool

		err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_locks "+
			"WHERE relation = pg_catalog.to_regclass($1)::pg_catalog.oid AND NOT granted)",
			pgx.Identifier{schema, ledgerTable}.Sanitize()).Scan(&waiting)
		if err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}

		if waiting {
			return
		}

		select {
		case res := <-done:
			t.Fatalf("Migrate returned %v before waiting for the ledger", res)
		case <-ctx.Done():
			t.Fatal("no session waited for the ledger within ten seconds")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
