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
// statement names the table schema-qualified, and runs on a session whose search_path the runner
// has pinned to pg_catalog, pg_temp, so the operators, functions and types it names resolve in
// pg_catalog: the column types and the now() default the table is created with included.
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

// create creates the schema and the ledger's table when either is missing, and then refuses them as
// verifyOwner does. Run in one transaction, a refusal rolls back what it created: a table created in
// a schema another role owns does not stay behind.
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

// ledgerQuery reads, in one row, the owner of the ledger's schema and of its table, each as text
// and whether the runner accepts it, whether the table is an ordinary table that is not a
// partition, and whether it carries a trigger other than the internal ones of its constraints. It
// takes the schema's name and the table's, and returns no row when either is missing. The runner
// accepts an owner that is the current role itself, or pg_database_owner while the current role
// owns the current database: pg_database_owner, the owner of the public schema, has the database's
// owner as its one implicit member, which pg_auth_members does not record. pg_database_owner is
// looked up by name in pg_roles, so the query runs on a server without that role and matches
// nothing there. It runs with the search_path pinned to pg_catalog, pg_temp, so its operators
// resolve in pg_catalog, and every catalog, function and type it reads is also named with
// pg_catalog, so no temporary table can shadow a catalog it reads, whatever the search_path.
const ledgerQuery = `WITH runner(roleid) AS (
	SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user
), accepted(roleid) AS (
	SELECT roleid FROM runner
	UNION ALL
	SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'pg_database_owner'
		AND (SELECT datdba FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()) =
			(SELECT roleid FROM runner)
)
SELECT n.nspowner::pg_catalog.regrole::pg_catalog.text,
	n.nspowner IN (SELECT roleid FROM accepted),
	c.relowner::pg_catalog.regrole::pg_catalog.text,
	c.relowner IN (SELECT roleid FROM accepted),
	c.relkind = 'r' AND NOT c.relispartition,
	EXISTS (SELECT 1 FROM pg_catalog.pg_trigger t WHERE t.tgrelid = c.oid AND NOT t.tgisinternal)
FROM pg_catalog.pg_namespace n
JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid AND c.relname = $2
WHERE n.nspname = $1`

// verifyOwner refuses a schema or ledger table not owned by the current role, which is the role
// the session opened with, both when the run starts and, once the session is reset, when a
// Migration is recorded. IF NOT EXISTS accepts objects created ahead of time by anyone, and their
// owner can rewrite the ledger's rows and plant a trigger, rule or default on it that every ledger
// INSERT runs as the role doing the INSERT. Membership of the owner is not enough: every other
// member of a shared owner role can SET ROLE to it and plant the same trigger, and a role that
// merely holds more privileges than the owner, a superuser included, is refused the same way. A
// ledger meant to belong to a group role is used by connecting as that role, set through the
// startup option role. The one owner accepted besides the current role is pg_database_owner when
// the current role owns the database, since that role has no member but the database's owner.
//
// It also refuses a ledger that is not an ordinary table, such as a partitioned table, whose
// INSERT fires the triggers of the partition it routes the row to, and a ledger carrying any
// trigger but the internal ones of its constraints: the owner can grant TRIGGER on it to another
// role, whose trigger every ledger INSERT would run as the role doing the INSERT, and the ledger
// needs none of its own. Every check reads one catalog row, in one round trip.
func (l pgLedger) verifyOwner(ctx context.Context) error {
	var (
		schemaOwner, tableOwner string
		schemaOwned, tableOwned bool
		ordinary, triggered     bool
	)

	err := l.q.QueryRow(ctx, ledgerQuery, l.schema, ledgerTable).
		Scan(&schemaOwner, &schemaOwned, &tableOwner, &tableOwned, &ordinary, &triggered)
	if err != nil {
		return fmt.Errorf("migrate: look up the ledger table %s in schema %s: %w", ledgerTable, l.schema, err)
	}

	switch {
	case !schemaOwned:
		return fmt.Errorf("migrate: the owner of schema %s is role %s, which is not the current role",
			l.schema, schemaOwner)
	case !tableOwned:
		return fmt.Errorf("migrate: the owner of the ledger table %s in schema %s is role %s, which is not the current role",
			ledgerTable, l.schema, tableOwner)
	case !ordinary:
		return fmt.Errorf("migrate: the ledger table %s in schema %s is not an ordinary table", ledgerTable, l.schema)
	case triggered:
		return fmt.Errorf("migrate: the ledger table %s in schema %s has a trigger", ledgerTable, l.schema)
	}

	return nil
}

// exists reports whether the ledger's table exists. A missing schema is a missing table.
func (l pgLedger) exists(ctx context.Context) (bool, error) {
	var found bool
	if err := l.q.QueryRow(ctx, "SELECT pg_catalog.to_regclass($1) IS NOT NULL", l.table()).Scan(&found); err != nil {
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

// lock locks the ledger table in SHARE ROW EXCLUSIVE mode until q's transaction ends. The mode
// conflicts with the locks CREATE TRIGGER, ALTER TABLE ENABLE TRIGGER and ALTER TABLE OWNER take, so
// none of them commits between the checks of record and its INSERT. ONLY locks the table alone: a
// partitioned ledger is refused by the check, so its partitions need no lock.
func (l pgLedger) lock(ctx context.Context) error {
	if _, err := l.q.Exec(ctx, "LOCK TABLE ONLY "+l.table()+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return fmt.Errorf("migrate: lock the ledger table %s in schema %s: %w", ledgerTable, l.schema, err)
	}

	return nil
}

// record enters m in the ledger, as the current role, which the caller has reset to the role the
// session opened with. q is a transaction at READ COMMITTED. It first locks the ledger, which is
// granted at once when the transaction already holds the lock, and at READ COMMITTED the checks
// that follow read every change committed before the lock was granted. It then checks the ledger
// again, since m may have given the ledger or its schema to another role, and another role may have
// planted a trigger, either of which the INSERT would fire.
func (l pgLedger) record(ctx context.Context, m Migration) error {
	if err := l.lock(ctx); err != nil {
		return err
	}

	if err := l.verifyOwner(ctx); err != nil {
		return err
	}

	_, err := l.q.Exec(ctx, "INSERT INTO "+l.table()+" (version, name, checksum) VALUES ($1, $2, $3)",
		m.Version, m.Name, m.Checksum)
	if err != nil {
		return fmt.Errorf("migrate: record %d_%s in the ledger: %w", m.Version, m.Name, err)
	}

	return nil
}
