// Package migrate applies a database's Migrations forward and records each in its Migration ledger.
//
// A Runner reads the Migrations at the root of an fs.FS, such as an embed.FS, and applies the ones
// the ledger does not hold, in version order. It runs on the direct endpoint, since the session
// advisory lock that serialises concurrent runs needs a real session: New refuses a Config whose
// Direct URL is empty with the *postgres.ConfigError of that role, a Pooled URL alone included.
//
// # Files
//
// A Migration is a file named <version>_<name>.sql at the root of the fs.FS, such as
// 0001_create_users.sql. The version is a non-negative integer that fits in 64 bits and orders
// the Migrations; its zero padding is not part of it, so 0001 and 1 are the same version. A file
// ending in ".sql" whose name does not have this form, or two files with the same version, make
// the run fail with an error naming the file. Files with other extensions and subdirectories are
// ignored. Every "\r\n" in a file is replaced by "\n" before its checksum is taken and before it
// runs, so a file checked out with either line ending matches its ledger entry.
//
// The Migrations are read from the root of the fs.FS alone. An embed.FS of a directory holds that
// directory at its root, so the Migrations inside it are reached through fs.Sub; passed as it is,
// the fs.FS holds no Migration, and Migrate succeeds having applied nothing:
//
//	//go:embed migrations/*.sql
//	var embedded embed.FS
//
//	files, err := fs.Sub(embedded, "migrations")
//
// # Forward only
//
// There are no down Migrations. A Migration that has been applied is not edited: the ledger holds
// the checksum of each, and a Migration whose file has changed, an applied version whose file is
// gone, or a pending Migration whose version is below the highest applied one is drift. While
// there is drift Migrate applies nothing and returns a *DriftError listing every Drift, each of
// kind ChecksumMismatch, MissingFile or OutOfOrder. A change to the schema is a new Migration.
//
// # Transactions
//
// Each Migration runs in one transaction together with its ledger entry, so a failure rolls
// both back. The SQL must not hold BEGIN, COMMIT or ROLLBACK of its own; one would end the
// transaction that records the Migration. Nor may it hold COPY FROM STDIN: the runner sends no
// copy data, and the run waits until its context ends.
//
// Every Migration of a run uses the same session, and each starts with the settings that session
// opened with: a SET, SET ROLE or SET SESSION AUTHORIZATION in one Migration lasts until it ends
// and does not reach the next, so Migrations applied together in one run behave as they do applied
// one run at a time. A Migration sees the search_path the connection opened with; the runner's own
// statements run with it set to pg_catalog, pg_temp, so no object in another schema resolves in
// them. The session is also reset before each ledger entry, so the entry is written as
// the role the session opened with, whatever role the Migration left.
//
// A file whose first line is "-- migrate:no-transaction" runs outside a transaction, for a
// statement such as CREATE INDEX CONCURRENTLY that cannot run inside one. It holds a single
// statement, since several sent together run in one implicit transaction. It is recorded after it
// succeeds, so a crash between the statement and its ledger entry leaves it unrecorded and the
// next run applies it again: such a statement is written to be run twice. IF NOT EXISTS is not
// enough for CREATE INDEX CONCURRENTLY: a failed build leaves an INVALID index
// (pg_index.indisvalid is false), and a rerun of CREATE INDEX CONCURRENTLY IF NOT EXISTS skips it,
// so the Migration is recorded and the index stays unusable. A leftover invalid index is removed
// first by DROP INDEX CONCURRENTLY IF EXISTS, which, being a statement of its own, is a
// preceding no-transaction Migration; otherwise indisvalid is checked after the build.
//
// # Errors
//
// A Migration that fails stops the run with a *MigrationError holding its version, its name and
// the cause, and Migrate returns the Migrations applied before it. Both error types are matched
// with errors.As.
//
// # The ledger
//
// The ledger is the table migrations_ledger in the schema DefaultSchema, or the one WithSchema
// names. The Runner creates the schema and the table when they are missing, with CREATE SCHEMA IF
// NOT EXISTS, which checks the CREATE privilege on the database even when the schema exists. The
// role of the Direct URL therefore needs that privilege, or the schema created ahead of time and
// the privilege all the same. A schema or table created ahead of time is owned by the role the
// Direct URL connects as, or Migrate refuses to run, even for a superuser and even when that role
// is a member of the owner: the owner of the ledger, and every member of it, controls its rows and
// the triggers that every ledger entry fires as the migrating role. A ledger owned by a group role
// is used by connecting as that role, set with the startup option role in the Direct URL. The
// public schema, owned by pg_database_owner, is accepted when the role connects as the database's
// owner. The ledger is an ordinary table, not a partitioned one, carrying no trigger but the
// internal ones of its constraints, or Migrate refuses it. Each ledger entry is written as the role
// the session opened with, in a transaction that locks the ledger against new triggers, and the
// owner and the triggers are checked again before it, so a Migration that gives the ledger or its
// schema to another role is refused: it fails, and a Migration in a transaction rolls back with
// it, while a no-transaction one has already run and stays unrecorded. Once the ledger exists,
// Status refuses it, or its schema, when another role owns it, before it reads the ledger; it
// creates nothing.
package migrate
