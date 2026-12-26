package migrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"go.vipengele.org/postgres"
)

// DefaultSchema is the schema that holds the Migration ledger unless WithSchema names another.
const DefaultSchema = "vpg"

// maxIdentifierLength is the longest identifier Postgres keeps; it truncates a longer one.
const maxIdentifierLength = 63

// closeTimeout bounds the close of a run's connection, which runs on a context detached from the
// caller's so a cancelled run still ends its session and releases its lock.
const closeTimeout = 5 * time.Second

// lockPollInterval is how long a run waiting for the lock sleeps between two tries.
const lockPollInterval = 250 * time.Millisecond

// pinSearchPath is the search_path the runner's own statements run with. pg_catalog comes first,
// so no operator, function or type in another schema resolves in them, and pg_temp is searched
// last, so a temporary table cannot shadow a catalog. Operators and functions are never looked up
// in pg_temp.
const pinSearchPath = "SET search_path = pg_catalog, pg_temp"

// A Runner applies the Migrations of an fs.FS to one database over the direct endpoint. Each call
// opens a connection of its own and closes it when it returns.
//
// A Migration's SQL is sent as one simple-protocol query, so a file may hold several statements
// and takes no parameters. A Migration run in a transaction must not hold BEGIN, COMMIT or
// ROLLBACK of its own: the runner does not detect them, and one would end the transaction that
// also records the Migration in the ledger. A Migration marked "-- migrate:no-transaction" holds
// one statement, since several sent together run in one implicit transaction, where a statement
// such as CREATE INDEX CONCURRENTLY fails. A Migration must not hold COPY FROM STDIN: the runner
// sends no copy data, and the run waits until ctx ends.
type Runner struct {
	conn   *pgx.ConnConfig
	files  fs.FS
	schema string
	logger *slog.Logger
}

// An Option configures a Runner.
type Option func(*Runner)

// WithSchema names the schema that holds the Migration ledger, DefaultSchema when it is not given.
// The runner creates the schema when it is missing. The table's name, migrations_ledger, is fixed.
func WithSchema(name string) Option {
	return func(r *Runner) { r.schema = name }
}

// New returns a Runner applying the Migrations at the root of files to the database of cfg. An
// embed.FS of a directory holds that directory at its root, so it is passed through
// fs.Sub(embedded, "migrations"); as it is, it holds no Migration and Migrate applies nothing. It
// reaches the database only through cfg's direct role, so it fails with the *postgres.ConfigError
// of that role when no Direct URL is set, a Pooled URL alone included. It also fails when the
// schema is empty, holds a NUL byte or is longer than 63 bytes. It dials nothing. Records of the
// run go to cfg.Logger, and nowhere when it is nil.
func New(cfg postgres.Config, files fs.FS, opts ...Option) (*Runner, error) {
	cc, err := cfg.ConnConfig(postgres.Direct)
	if err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}

	r := &Runner{conn: cc, files: files, schema: DefaultSchema, logger: cfg.Logger}
	for _, opt := range opts {
		opt(r)
	}

	if r.logger == nil {
		r.logger = slog.New(slog.DiscardHandler)
	}

	switch {
	case r.schema == "":
		return nil, errors.New("migrate: the schema is empty")
	case strings.ContainsRune(r.schema, 0):
		return nil, errors.New("migrate: the schema holds a NUL byte")
	case len(r.schema) > maxIdentifierLength:
		return nil, fmt.Errorf("migrate: the schema is longer than %d bytes", maxIdentifierLength)
	}

	return r, nil
}

// Migrate applies every pending Migration in version order and returns those it applied, none
// when nothing is pending.
//
// ctx bounds every operation on the database, the wait for the lock included. Reading the fs.FS
// does not observe it: a read that blocks holds Migrate past the deadline.
//
// It holds a session advisory lock for the whole run, so runs against the same schema started
// together apply one after the other and the later ones find nothing pending. It waits for the
// lock as long as ctx allows, logging at info level that it waits, so a caller bounds the wait with
// a deadline on ctx: the wait tries for the lock at a short interval, so lock_timeout and
// statement_timeout do not end it, and runs waiting together take the lock in no particular order.
// It then creates the schema and the ledger when they are missing, and refuses
// with a *DriftError, applying nothing, when the ledger and the files disagree.
//
// The lock's key derives from the schema name alone, so any session allowed to take a bigint
// advisory lock in the database, by default every role that can connect, can hold the key and
// stall the run: every bigint acquisition function conflicts with the run's exclusive lock,
// pg_advisory_lock, pg_advisory_lock_shared, pg_advisory_xact_lock, pg_advisory_xact_lock_shared
// and the pg_try_ form of each. A shared database can REVOKE EXECUTE on all of them FROM PUBLIC and
// grant them to the roles that migrate; a deadline on ctx still bounds the wait.
//
// Each Migration runs in one transaction with its ledger entry, or, marked no-transaction, outside
// one and is recorded after it succeeds. Each starts with the session settings the connection
// opened with, whatever SET, SET ROLE or SET SESSION AUTHORIZATION the ones before it ran. The
// first that fails stops the run with a *MigrationError, returned with the Migrations applied
// before it, which stay applied.
func (r *Runner) Migrate(ctx context.Context) ([]Migration, error) {
	migrations, err := load(r.files)
	if err != nil {
		return nil, err
	}

	conn, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer closeConn(ctx, conn)

	if err := pinSession(ctx, conn); err != nil {
		return nil, err
	}

	if err := r.lock(ctx, conn); err != nil {
		return nil, err
	}

	err = postgres.InTx(ctx, conn, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return pgLedger{q: tx, schema: r.schema}.create(ctx)
	})
	if err != nil {
		return nil, err
	}

	l := pgLedger{q: conn, schema: r.schema}

	applied, err := l.applied(ctx)
	if err != nil {
		return nil, err
	}

	pending, err := plan(migrations, applied)
	if err != nil {
		return nil, err
	}

	var done []Migration

	for _, m := range pending {
		if len(done) > 0 {
			if err := resetSession(ctx, conn, betweenReset); err != nil {
				return done, err
			}
		}

		if err := r.apply(ctx, conn, m); err != nil {
			return done, &MigrationError{Version: m.Version, Name: m.Name, Err: err}
		}

		r.logger.LogAttrs(ctx, slog.LevelInfo, "migrate: applied",
			slog.Int64("version", m.Version),
			slog.String("name", m.Name),
			slog.String("schema", r.schema),
		)

		done = append(done, m)
	}

	return done, nil
}

// A State is where a Migration stands against the Migration ledger.
type State int

const (
	// Pending is a Migration not in the ledger.
	Pending State = iota + 1

	// Applied is a Migration in the ledger whose file matches its entry.
	Applied

	// Drifted is a Migration on which the ledger and the files disagree; Migrate refuses to run
	// while any is.
	Drifted
)

// String returns the name of the state.
func (s State) String() string {
	switch s {
	case Pending:
		return "pending"
	case Applied:
		return "applied"
	case Drifted:
		return "drifted"
	default:
		return fmt.Sprintf("State(%d)", int(s))
	}
}

// A MigrationStatus is where one Migration stands.
type MigrationStatus struct {
	// Version is the Migration's version.
	Version int64

	// Name is the Migration's name, from its file, or from its ledger entry when the file is
	// missing.
	Name string

	// State is where the Migration stands.
	State State

	// AppliedAt is when the Migration was applied, and zero when it is not in the ledger.
	AppliedAt time.Time

	// Drift is how the ledger and the files disagree when State is Drifted, and zero otherwise.
	Drift DriftKind
}

// Status reports every Migration in the files or the ledger, ordered by version. It takes no lock
// and writes nothing: a missing schema or ledger reports every Migration pending and creates
// neither. A schema or ledger owned by a role other than the connecting role is refused as Migrate
// refuses it, before the ledger is read: a view in the schema resolves as the ledger, and reading
// it runs its owner's functions as the caller. Any other failure to read the ledger, a missing privilege included, is returned.
func (r *Runner) Status(ctx context.Context) ([]MigrationStatus, error) {
	migrations, err := load(r.files)
	if err != nil {
		return nil, err
	}

	conn, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer closeConn(ctx, conn)

	if err := pinSession(ctx, conn); err != nil {
		return nil, err
	}

	l := pgLedger{q: conn, schema: r.schema}

	found, err := l.exists(ctx)
	if err != nil {
		return nil, err
	}

	var applied []Record

	if found {
		if err = l.verifyOwner(ctx); err != nil {
			return nil, err
		}

		if applied, err = l.applied(ctx); err != nil {
			return nil, err
		}
	}

	return status(migrations, applied), nil
}

// status returns where each Migration of migrations and applied stands, ordered by version. An
// applied version with no file is reported Drifted with the name and time of its entry.
func status(migrations []Migration, applied []Record) []MigrationStatus {
	drifts := make(map[int64]DriftKind)

	if _, err := plan(migrations, applied); err != nil {
		if de := (*DriftError)(nil); errors.As(err, &de) {
			for _, d := range de.Drifts {
				drifts[d.Version] = d.Kind
			}
		}
	}

	records := make(map[int64]Record, len(applied))
	for _, rec := range applied {
		records[rec.Version] = rec
	}

	out := make([]MigrationStatus, 0, len(migrations)+len(applied))

	for _, m := range migrations {
		s := MigrationStatus{Version: m.Version, Name: m.Name, State: Pending}

		if rec, ok := records[m.Version]; ok {
			s.State = Applied
			s.AppliedAt = rec.AppliedAt

			delete(records, m.Version)
		}

		if kind, ok := drifts[m.Version]; ok {
			s.State = Drifted
			s.Drift = kind
		}

		out = append(out, s)
	}

	for _, rec := range records {
		out = append(out, MigrationStatus{
			Version:   rec.Version,
			Name:      rec.Name,
			State:     Drifted,
			AppliedAt: rec.AppliedAt,
			Drift:     MissingFile,
		})
	}

	slices.SortFunc(out, func(a, b MigrationStatus) int { return cmp.Compare(a.Version, b.Version) })

	return out
}

// connect opens one connection to the direct endpoint. It is not a pool: the advisory lock is held
// by the session, which has to be the one every statement of the run uses.
func (r *Runner) connect(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.ConnectConfig(ctx, r.conn)
	if err != nil {
		return nil, fmt.Errorf("migrate: connect to the direct endpoint: %w", err)
	}

	return conn, nil
}

// pinSession sets conn's search_path to pinSearchPath for the runner's own statements. A schema
// ahead of pg_catalog on the configured search_path, or an exact-match operator anywhere on it,
// would otherwise resolve an operator, function or type of those statements to an object its
// owner controls, run as the migrating role or deciding the owner check.
func pinSession(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, pinSearchPath); err != nil {
		return fmt.Errorf("migrate: set the search_path: %w", err)
	}

	return nil
}

// closeConn closes conn, ending its session and every advisory lock it holds.
func closeConn(ctx context.Context, conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()

	_ = conn.Close(ctx)
}

// lock takes the run's session advisory lock on conn, waiting as long as ctx allows. The lock is
// released when the session ends.
//
// The wait polls instead of calling pg_advisory_lock, whose statement holds a snapshot for as long
// as it blocks. CREATE INDEX CONCURRENTLY in the run holding the lock waits for every older
// snapshot, so the two runs would deadlock, and Postgres could cancel the build and leave the index
// invalid. Between two tries this session holds no snapshot.
func (r *Runner) lock(ctx context.Context, conn *pgx.Conn) error {
	key := lockKey(r.schema)

	taken, err := tryLock(ctx, conn, key)
	if err != nil {
		return fmt.Errorf("migrate: take the migration lock: %w", err)
	}

	if taken {
		return nil
	}

	r.logger.LogAttrs(ctx, slog.LevelInfo, "migrate: waiting for the migration lock held by another run",
		slog.String("schema", r.schema),
	)

	for !taken {
		select {
		case <-ctx.Done():
			return fmt.Errorf("migrate: wait for the migration lock: %w", ctx.Err())
		case <-time.After(lockPollInterval):
		}

		if taken, err = tryLock(ctx, conn, key); err != nil {
			return fmt.Errorf("migrate: wait for the migration lock: %w", err)
		}
	}

	return nil
}

// tryLock takes the session advisory lock key on conn if no other session holds it, and reports
// whether it did. It runs with the search_path pinned, and the call also names pg_catalog and casts
// the key, so an overload in a schema on the configured search_path cannot capture it and run as
// the migrating role.
func tryLock(ctx context.Context, conn *pgx.Conn, key int64) (bool, error) {
	var taken bool

	err := conn.QueryRow(ctx, "SELECT pg_catalog.pg_try_advisory_lock($1::pg_catalog.int8)", key).Scan(&taken)

	return taken, err
}

// lockKey is the advisory lock key of the ledger in schema: the 64-bit FNV-1a hash of
// "vpg.migrations:<schema>", its big-endian bytes read as the two's-complement bigint the lock
// functions take.
func lockKey(schema string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("vpg.migrations:" + schema))

	var key int64
	for _, b := range h.Sum(nil) {
		key = key<<8 | int64(b)
	}

	return key
}

// recordReset returns the session to the settings it opened with before a Migration is recorded,
// so no SET of the Migration reaches its ledger entry, and pins the search_path again for the
// runner's own statements. Every statement is allowed inside a transaction block, where the reset
// lasts past the commit. RESET ALL leaves the role and the session authorization as they are. SET
// SESSION AUTHORIZATION DEFAULT restores the session user to the login role and, as Postgres resets
// role together with session_authorization, the role to the one the session opened with: none, or
// a role set at startup through the role parameter, options, or ALTER ROLE or DATABASE SET.
// DISCARD ALL is not used: it would also release the run's advisory lock, and it is refused inside
// a transaction block.
const recordReset = "SET SESSION AUTHORIZATION DEFAULT; RESET ALL; " + pinSearchPath

// betweenReset is recordReset that also drops the session's temporary objects, run between two
// Migrations, outside any transaction, so neither a SET nor a temporary table of one reaches the
// next. DISCARD TEMP drops every temporary table, whichever role created it. It is not part of
// recordReset: inside the Migration's transaction it fails on a temporary table still used by an
// open cursor or a pending deferred trigger event, which only the end of the transaction releases.
const betweenReset = "SET SESSION AUTHORIZATION DEFAULT; RESET ALL; DISCARD TEMP; " + pinSearchPath

// resetSession runs reset on conn: recordReset or betweenReset.
func resetSession(ctx context.Context, conn *pgx.Conn, reset string) error {
	if err := execDiscard(ctx, conn.PgConn(), reset); err != nil {
		return fmt.Errorf("migrate: reset the session settings: %w", err)
	}

	return nil
}

// execDiscard runs sql on pc as one simple-protocol query and discards every row it returns as it
// arrives, so a Migration returning a large result is never held in memory. The error of each
// result's Close is not kept: every message a result reads passes through the MultiResultReader,
// which records the statement's ErrorResponse or the failure of the exchange, and its Close returns
// that error.
func execDiscard(ctx context.Context, pc *pgconn.PgConn, sql string) error {
	mrr := pc.Exec(ctx, sql)

	for mrr.NextResult() {
		_, _ = mrr.ResultReader().Close()
	}

	return mrr.Close()
}

// apply runs m on conn and records it in the ledger: in one transaction, or, for a no-transaction
// Migration, in a transaction of its own after the Migration succeeds. The session is reset between
// m and its record, so the ledger entry is written as the role the session opened with, whatever
// role m left; a SET SESSION AUTHORIZATION or SET ROLE in m does not decide who inserts into the
// ledger. m runs with the search_path the connection opened with, restored by RESET search_path,
// and the reset after it pins the search_path again for the record. That reset leaves m's
// temporary objects, which may still be in use until m's transaction ends, to the reset before the
// next Migration. A transaction that fails rolls both back, leaving the search_path pinned as it
// was before the transaction began.
//
// A transactional m runs only once its transaction holds the lock on the ledger, so the lock is
// never waited for, behind a VACUUM, ANALYZE or CREATE INDEX on the ledger, while m holds its own
// locks on application tables. record checks the ledger again after m, before the INSERT.
//
// Both transactions are READ COMMITTED, whatever default_transaction_isolation says, so the checks
// of record, which follow the lock on the ledger, read every trigger committed before the check
// runs: a snapshot an earlier statement of the transaction took would not show it.
func (r *Runner) apply(ctx context.Context, conn *pgx.Conn, m Migration) error {
	if m.NoTransaction {
		if _, err := conn.Exec(ctx, "RESET search_path"); err != nil {
			return err
		}

		if err := execDiscard(ctx, conn.PgConn(), m.SQL); err != nil {
			return err
		}

		if err := resetSession(ctx, conn, recordReset); err != nil {
			return err
		}

		return postgres.InTx(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
			return pgLedger{q: tx, schema: r.schema}.record(ctx, m)
		})
	}

	return postgres.InTx(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		if err := (pgLedger{q: tx, schema: r.schema}).lock(ctx); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, "RESET search_path"); err != nil {
			return err
		}

		if err := execDiscard(ctx, tx.Conn().PgConn(), m.SQL); err != nil {
			return err
		}

		if err := resetSession(ctx, tx.Conn(), recordReset); err != nil {
			return err
		}

		return pgLedger{q: tx, schema: r.schema}.record(ctx, m)
	})
}
