package migrate

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ledgerTable is the name of the Migration ledger's table in the runner's schema.
const ledgerTable = "migrations_ledger"

// querier runs statements. *pgx.Conn and pgx.Tx satisfy it.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// pgLedger is the Migration ledger held in the table migrations_ledger of a schema. Every
// statement names the table schema-qualified, so search_path plays no part.
type pgLedger struct {
	q      querier
	schema string
}

var _ ledger = pgLedger{}

// quotedSchema returns the schema as a quoted identifier.
func (l pgLedger) quotedSchema() string {
	return pgx.Identifier{l.schema}.Sanitize()
}

// table returns the ledger's table, schema-qualified and quoted.
func (l pgLedger) table() string {
	return pgx.Identifier{l.schema, ledgerTable}.Sanitize()
}

// create creates the schema and the ledger's table when either is missing.
func (l pgLedger) create(ctx context.Context) error {
	if _, err := l.q.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+l.quotedSchema()); err != nil {
		return fmt.Errorf("migrate: create schema %s: %w", l.schema, err)
	}

	_, err := l.q.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+l.table()+` (
	version bigint PRIMARY KEY,
	name text NOT NULL,
	checksum text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now()
)`)
	if err != nil {
		return fmt.Errorf("migrate: create the ledger in schema %s: %w", l.schema, err)
	}

	return l.verifyOwner(ctx)
}

// ownerQuery reports the role owning the object its owner subquery names, as text, and whether the
// connecting role is that role or a direct or indirect member of it. Membership is read from
// pg_auth_members rather than pg_has_role, which reports a superuser as a member of every role and
// would accept the case that matters most: a lower-privilege owner's trigger run as a superuser.
const ownerQuery = `WITH RECURSIVE runner(roleid) AS (
	SELECT oid FROM pg_roles WHERE rolname = current_user
	UNION
	SELECT m.roleid FROM pg_auth_members m JOIN runner r ON m.member = r.roleid
), owner(roleid) AS (%s)
SELECT o.roleid::regrole::text, o.roleid IN (SELECT roleid FROM runner) FROM owner o`

// verifyOwner refuses a schema or ledger table whose owner is neither the connecting role nor a
// role it is a member of. IF NOT EXISTS accepts objects created ahead of time by anyone, and their
// owner can rewrite the ledger's rows and plant a trigger on it that every ledger INSERT runs as the
// connecting role. A member of the owner can already act as it, so membership is accepted; a
// role that merely holds more privileges than the owner, a superuser included, is not.
func (l pgLedger) verifyOwner(ctx context.Context) error {
	checks := []struct {
		object string
		owner  string
		arg    string
	}{
		{
			object: "schema " + l.schema,
			owner:  "SELECT nspowner FROM pg_namespace WHERE nspname = $1",
			arg:    l.schema,
		},
		{
			object: "the ledger table " + ledgerTable + " in schema " + l.schema,
			owner:  "SELECT relowner FROM pg_class WHERE oid = to_regclass($1)",
			arg:    l.table(),
		},
	}

	for _, c := range checks {
		var (
			owner  string
			member bool
		)

		if err := l.q.QueryRow(ctx, fmt.Sprintf(ownerQuery, c.owner), c.arg).Scan(&owner, &member); err != nil {
			return fmt.Errorf("migrate: look up the owner of %s: %w", c.object, err)
		}

		if !member {
			return fmt.Errorf("migrate: the owner of %s is role %s, which the connecting role is not a member of",
				c.object, owner)
		}
	}

	return nil
}

// exists reports whether the ledger's table exists. A missing schema is a missing table.
func (l pgLedger) exists(ctx context.Context) (bool, error) {
	var found bool
	if err := l.q.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", l.table()).Scan(&found); err != nil {
		return false, fmt.Errorf("migrate: look up the ledger in schema %s: %w", l.schema, err)
	}

	return found, nil
}

func (l pgLedger) applied(ctx context.Context) ([]Record, error) {
	rows, err := l.q.Query(ctx, "SELECT version, name, checksum, applied_at FROM "+l.table())
	if err != nil {
		return nil, fmt.Errorf("migrate: read the ledger in schema %s: %w", l.schema, err)
	}

	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Record, error) {
		var r Record
		err := row.Scan(&r.Version, &r.Name, &r.Checksum, &r.AppliedAt)

		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("migrate: read the ledger in schema %s: %w", l.schema, err)
	}

	return records, nil
}

func (l pgLedger) record(ctx context.Context, m Migration) error {
	_, err := l.q.Exec(ctx, "INSERT INTO "+l.table()+" (version, name, checksum) VALUES ($1, $2, $3)",
		m.Version, m.Name, m.Checksum)
	if err != nil {
		return fmt.Errorf("migrate: record %d_%s in the ledger: %w", m.Version, m.Name, err)
	}

	return nil
}
