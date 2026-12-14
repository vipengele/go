package migrate

import (
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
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
