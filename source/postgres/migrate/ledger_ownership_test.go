package migrate

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// A schema and ledger owned by a role the runner's role is a member of are accepted: the runner can
// already act as their owner.
func TestMigrateAcceptsALedgerOwnedByARoleTheRunnerIsAMemberOf(t *testing.T) {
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

	if _, err := r.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
}
