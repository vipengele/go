package migrate

import (
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The tests in this file need the database of ../testdata/compose.yaml and skip without it.

// recordedConn is a connection to the server that records the text of every simple-protocol query
// written to it, after the startup message.
type recordedConn struct {
	net.Conn

	mu      sync.Mutex
	started bool
	pending []byte
	queries *[]string
}

func (c *recordedConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.pending = append(c.pending, p...)

	for {
		if !c.started {
			if len(c.pending) < 4 {
				break
			}

			n := int(binary.BigEndian.Uint32(c.pending))
			if len(c.pending) < n {
				break
			}

			c.pending, c.started = c.pending[n:], true

			continue
		}

		if len(c.pending) < 5 {
			break
		}

		n := 1 + int(binary.BigEndian.Uint32(c.pending[1:]))
		if len(c.pending) < n {
			break
		}

		if c.pending[0] == 'Q' {
			*c.queries = append(*c.queries, strings.TrimSuffix(string(c.pending[5:n]), "\x00"))
		}

		c.pending = c.pending[n:]
	}

	c.mu.Unlock()

	return c.Conn.Write(p)
}

// The first Migration runs on the session as the runner opened and pinned it, and the session is
// reset only once a Migration has run on it.
func TestFirstMigrationRunsWithoutASessionReset(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	fsys := threeTables(schema)
	r := runner(t, cfg, schema, fsys)

	// The recorder parses the bytes written to the socket, which TLS encrypts.
	if r.conn.TLSConfig != nil {
		t.Skip("the Direct URL negotiates TLS; the test records plaintext queries and needs sslmode=disable")
	}

	var queries []string

	r.conn.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}

		return &recordedConn{Conn: conn, queries: &queries}, nil
	}

	if _, err := r.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	first := string(fsys["001_a.sql"].Data)
	resets := 0

	for _, q := range queries {
		if q == first {
			break
		}

		if strings.HasPrefix(q, "SET SESSION AUTHORIZATION DEFAULT") {
			resets++
		}
	}

	if !strings.Contains(strings.Join(queries, "\n"), first) {
		t.Fatalf("the first Migration was never sent; queries: %q", queries)
	}

	if resets != 0 {
		t.Fatalf("the session was reset %d times before the first Migration; queries: %q", resets, queries)
	}
}

// waitSignal is a slog handler that closes waiting once the runner logs that it waits for the lock,
// with the schema it waits on.
type waitSignal struct {
	schema  string
	once    *sync.Once
	waiting chan struct{}
}

func (h waitSignal) Enabled(context.Context, slog.Level) bool { return true }

func (h waitSignal) Handle(_ context.Context, rec slog.Record) error {
	if rec.Level != slog.LevelInfo || !strings.Contains(rec.Message, "waiting for the migration lock") {
		return nil
	}

	rec.Attrs(func(a slog.Attr) bool {
		if a.Key == "schema" && a.Value.String() == h.schema {
			h.once.Do(func() { close(h.waiting) })
		}

		return true
	})

	return nil
}

func (h waitSignal) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h waitSignal) WithGroup(string) slog.Handler { return h }

// A run that finds the lock held logs at info level that it waits, naming the schema, and applies
// once the lock is released.
func TestMigrateLogsThatItWaitsForTheLock(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()

	holder := dial(ctx, t, cfg)
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey(schema)); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	waiting := make(chan struct{})
	cfg.Logger = slog.New(waitSignal{schema: schema, once: &sync.Once{}, waiting: waiting})
	r := runner(t, cfg, schema, threeTables(schema))

	done := make(chan error, 1)

	go func() {
		_, err := r.Migrate(ctx)
		done <- err
	}()

	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("Migrate returned %v without logging that it waits for the lock", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Migrate did not log that it waits for the lock")
	}

	if _, err := holder.Exec(ctx, "SELECT pg_advisory_unlock($1)", lockKey(schema)); err != nil {
		t.Fatalf("release the lock: %v", err)
	}

	if err := <-done; err != nil {
		t.Fatalf("Migrate: %v", err)
	}
}

// holdAfterFirst is a slog handler that, when the runner logs its first applied Migration, closes
// applied and holds the run there, with the lock taken, until release is closed or the run's
// context ends.
type holdAfterFirst struct {
	slog.Handler

	once    *sync.Once
	applied chan struct{}
	release chan struct{}
}

func (h holdAfterFirst) Enabled(context.Context, slog.Level) bool { return true }

func (h holdAfterFirst) Handle(ctx context.Context, rec slog.Record) error {
	if rec.Message == "migrate: applied" {
		h.once.Do(func() {
			close(h.applied)

			select {
			case <-h.release:
			case <-ctx.Done():
			}
		})
	}

	return nil
}

// A run waiting for the lock does not hold up CREATE INDEX CONCURRENTLY in the run that holds it,
// which waits for every older snapshot in the database: both runs succeed and the index is valid.
func TestMigrateBuildsAnIndexConcurrentlyWhileAnotherRunWaits(t *testing.T) {
	t.Parallel()

	cfg, schema := database(t)
	ctx := t.Context()
	conn := dial(ctx, t, cfg)
	fsys := files(schema, map[string]string{
		"001_a.sql": "CREATE TABLE {s}.a (id int);",
		"002_i.sql": "-- migrate:no-transaction\nCREATE INDEX CONCURRENTLY a_i ON {s}.a (id);",
	})

	type result struct {
		applied []Migration
		err     error
	}

	start := func(r *Runner) <-chan result {
		done := make(chan result, 1)

		go func() {
			applied, err := r.Migrate(ctx)
			done <- result{applied: applied, err: err}
		}()

		return done
	}

	hold := holdAfterFirst{
		Handler: slog.DiscardHandler,
		once:    &sync.Once{},
		applied: make(chan struct{}),
		release: make(chan struct{}),
	}
	cfg.Logger = slog.New(hold)
	builder := start(runner(t, cfg, schema, fsys))

	select {
	case <-hold.applied:
	case res := <-builder:
		t.Fatalf("the first run returned %v before it applied a Migration", res)
	case <-time.After(10 * time.Second):
		t.Fatal("the first run applied no Migration within ten seconds")
	}

	cfg.Logger = nil
	r := runner(t, cfg, schema, fsys)
	tries := &lockTries{}
	r.conn.Tracer = tries
	waiter := start(r)

	awaitLockWait(t, conn, schema, tries, waiter)
	close(hold.release)

	built, waited := <-builder, <-waiter
	if built.err != nil || waited.err != nil {
		t.Fatalf("Migrate: the run building the index got %v, the waiting run %v, want no error", built.err, waited.err)
	}

	if got := versions(built.applied); !slices.Equal(got, []int64{1, 2}) || len(waited.applied) != 0 {
		t.Fatalf("the runs applied %v and %v, want [1 2] and none", got, versions(waited.applied))
	}

	if got := ledgerVersions(t, conn, schema); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("ledger holds %v, want [1 2]", got)
	}

	var valid bool
	if err := conn.QueryRow(ctx, "SELECT indisvalid FROM pg_catalog.pg_index WHERE indexrelid = to_regclass($1)",
		pgx.Identifier{schema, "a_i"}.Sanitize()).Scan(&valid); err != nil {
		t.Fatalf("read pg_index: %v", err)
	}

	if !valid {
		t.Fatal("the index is not valid")
	}
}

// awaitLockWait returns once the run traced by tries is waiting for the lock of schema: blocked in
// a lock statement, or past one it sent after finding the lock held. It fails t when the run sends
// on done first or ten seconds pass.
func awaitLockWait[T any](t *testing.T, conn *pgx.Conn, schema string, tries *lockTries, done <-chan T) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	for {
		var blocked bool

		// A bigint key is held as its high half in classid and its low half in objid, with objsubid 1.
		err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_locks WHERE locktype = 'advisory' "+
			"AND (classid::bigint << 32) | objid::bigint = $1 AND objsubid = 1 AND NOT granted)",
			lockKey(schema)).Scan(&blocked)
		if err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}

		// The third lock statement starts only after the second has ended.
		if blocked || tries.started.Load() >= 3 {
			return
		}

		select {
		case res := <-done:
			t.Fatalf("Migrate returned %v before waiting for the lock", res)
		case <-ctx.Done():
			t.Fatal("the run did not wait for the lock within ten seconds")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
