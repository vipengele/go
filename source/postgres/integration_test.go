package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.vipengele.org/postgres"
	"go.vipengele.org/postgres/internal/pgtest"
)

// The tests in this file need the database of testdata/compose.yaml and skip without it.

const (
	// clients is how many client connections run statements at once, well above the two server
	// connections PgBouncer holds, so clients wait for each other and move between servers.
	clients = 8

	// statements is how many statements each client runs per round.
	statements = 50
)

// connect returns a pool for role over the test database, closed when t ends.
func connect(t *testing.T, role postgres.Role, pool postgres.PoolConfig) *pgxpool.Pool {
	t.Helper()

	direct, pooled := pgtest.URLs(t)

	cfg := postgres.Config{Direct: direct, Pooled: pooled}
	if role == postgres.Direct {
		cfg.DirectPool = pool
	} else {
		cfg.PooledPool = pool
	}

	p, err := postgres.Connect(t.Context(), cfg, role)
	if err != nil {
		t.Fatalf("Connect(%s): %v", role, err)
	}

	t.Cleanup(p.Close)

	if err := p.Ping(t.Context()); err != nil {
		t.Fatalf("Ping(%s): %v", role, err)
	}

	return p
}

// each runs fn on clients connections of p at once, each held for the whole of fn, and returns
// fn's errors.
func each(ctx context.Context, p *pgxpool.Pool, fn func(ctx context.Context, conn *pgxpool.Conn) error) []error {
	errs := make([]error, clients)

	var wg sync.WaitGroup

	for i := range clients {
		wg.Go(func() {
			conn, err := p.Acquire(ctx)
			if err != nil {
				errs[i] = fmt.Errorf("acquire: %w", err)

				return
			}
			defer conn.Release()

			errs[i] = fn(ctx, conn)
		})
	}

	wg.Wait()

	return errs
}

// The pooled role's default exec mode runs parameterised statements through a transaction pooler,
// and each client connection runs them on more than one server connection.
func TestPooledRoleRunsStatementsAcrossServerConnections(t *testing.T) {
	t.Parallel()

	p := connect(t, postgres.Pooled, postgres.PoolConfig{MaxConns: clients})

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	var (
		mu    sync.Mutex
		moved bool
	)

	// Which server connection serves a statement is up to PgBouncer, so rounds repeat until a
	// client has been seen on two of them.
	for round := 0; !moved; round++ {
		if round == 10 {
			t.Fatal("no client connection ran statements on more than one server connection; is the pooled URL a transaction pooler?")
		}

		errs := each(ctx, p, func(ctx context.Context, conn *pgxpool.Conn) error {
			backends := map[uint32]bool{}

			for i := range statements {
				var (
					got int64
					pid uint32
				)

				err := conn.QueryRow(ctx, "SELECT $1::int8 * $2::int8, pg_backend_pid()", i, 2).Scan(&got, &pid)
				if err != nil {
					return fmt.Errorf("statement %d: %w", i, err)
				}

				if want := int64(i) * 2; got != want {
					return fmt.Errorf("statement %d: got %d, want %d", i, got, want)
				}

				backends[pid] = true
			}

			if len(backends) > 1 {
				mu.Lock()
				moved = true
				mu.Unlock()
			}

			return nil
		})

		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// pgx's default exec mode names its prepared statements, which a transaction pooler without
// prepared statement support runs on whichever server connection is free: one client finds its
// statement missing, or another finds the name already taken.
func TestCacheStatementModeFailsThroughTransactionPooler(t *testing.T) {
	t.Parallel()

	p := connect(t, postgres.Pooled, postgres.PoolConfig{
		MaxConns:      clients,
		QueryExecMode: pgx.QueryExecModeCacheStatement,
	})

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	// 26000 is invalid_sql_statement_name, "prepared statement ... does not exist"; 42P05 is
	// duplicate_prepared_statement, "prepared statement ... already exists".
	expected := func(err error) bool {
		var pgErr *pgconn.PgError

		return errors.As(err, &pgErr) && (pgErr.Code == "26000" || pgErr.Code == "42P05")
	}

	for round := range 10 {
		errs := each(ctx, p, func(ctx context.Context, conn *pgxpool.Conn) error {
			for i := range statements {
				var got int64
				if err := conn.QueryRow(ctx, "SELECT $1::int8 + 1", i).Scan(&got); err != nil {
					return err
				}
			}

			return nil
		})

		failed := false

		for _, err := range errs {
			switch {
			case err == nil:
			case expected(err):
				failed = true
			default:
				t.Fatalf("round %d: unexpected error: %v", round, err)
			}
		}

		if failed {
			return
		}
	}

	t.Fatal("every statement succeeded in pgx's default exec mode; is the pooled URL a transaction pooler with max_prepared_statements = 0?")
}

// The direct role gives a client its own server connection, so a setting made by SET holds for
// the statements that follow it.
func TestDirectRoleHoldsSessionState(t *testing.T) {
	t.Parallel()

	p := connect(t, postgres.Direct, postgres.PoolConfig{})

	ctx := t.Context()

	conn, err := p.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SET pgtest.marker = 'held'"); err != nil {
		t.Fatalf("SET: %v", err)
	}

	var first uint32

	for i := range 10 {
		var (
			marker string
			pid    uint32
		)

		err := conn.QueryRow(ctx, "SELECT current_setting('pgtest.marker'), pg_backend_pid()").Scan(&marker, &pid)
		if err != nil {
			t.Fatalf("statement %d: %v", i, err)
		}

		if marker != "held" {
			t.Fatalf("statement %d: pgtest.marker = %q, want %q", i, marker, "held")
		}

		if i == 0 {
			first = pid
		} else if pid != first {
			t.Fatalf("statement %d ran on backend %d, want %d", i, pid, first)
		}
	}
}

// InTx commits what its function did when the function returns nil and rolls it back when the
// function returns an error, through the transaction pooler.
func TestInTxCommitsAndRollsBack(t *testing.T) {
	t.Parallel()

	direct := connect(t, postgres.Direct, postgres.PoolConfig{})
	pooled := connect(t, postgres.Pooled, postgres.PoolConfig{})

	ctx := t.Context()

	table := pgx.Identifier{"pgtest_intx_" + strconv.FormatInt(time.Now().UnixNano(), 36)}.Sanitize()

	if _, err := direct.Exec(ctx, "CREATE TABLE "+table+" (n int8 NOT NULL)"); err != nil {
		t.Fatalf("create table: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if _, err := direct.Exec(ctx, "DROP TABLE "+table); err != nil {
			t.Errorf("drop table: %v", err)
		}
	})

	count := func(ctx context.Context, q interface {
		QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	},
	) int64 {
		t.Helper()

		var n int64
		if err := q.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}

		return n
	}

	err := postgres.InTx(ctx, pooled, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO "+table+" (n) VALUES (1)")

		return err
	})
	if err != nil {
		t.Fatalf("InTx commit: %v", err)
	}

	if got := count(ctx, direct); got != 1 {
		t.Fatalf("after commit: %d rows, want 1", got)
	}

	errAbort := errors.New("abort")

	err = postgres.InTx(ctx, pooled, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO "+table+" (n) VALUES (2)"); err != nil {
			return err
		}

		// The transaction holds one server connection, so it sees its own insert.
		if got := count(ctx, tx); got != 2 {
			t.Errorf("inside the transaction: %d rows, want 2", got)
		}

		return errAbort
	})
	if !errors.Is(err, errAbort) {
		t.Fatalf("InTx rollback: got %v, want %v", err, errAbort)
	}

	if got := count(ctx, direct); got != 1 {
		t.Fatalf("after rollback: %d rows, want 1", got)
	}
}

// pgx closes the connection of a statement it gives up on, so a cancelled caller gets the cancellation
// alone and not the rollback that has no connection left.
func TestInTxReturnsTheCancellationAloneWhenAStatementIsCancelled(t *testing.T) {
	t.Parallel()

	p := connect(t, postgres.Direct, postgres.PoolConfig{MaxConns: 1})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	time.AfterFunc(100*time.Millisecond, cancel)

	var fnErr error

	err := postgres.InTx(ctx, p, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		_, fnErr = tx.Exec(ctx, "SELECT pg_sleep(30)")

		return fnErr
	})
	if !errors.Is(err, context.Canceled) || err != fnErr {
		t.Fatalf("InTx: %v, want the error of the statement alone, %v", err, fnErr)
	}

	if err := p.Ping(t.Context()); err != nil {
		t.Fatalf("Ping: %v, want the pool to have its connection back", err)
	}
}

// A pooled pool with a floor of 0 closes every connection once they have idled out, so an idle
// service holds no connection to a database that scales to zero.
func TestIdlePooledPoolDrainsToZeroConnections(t *testing.T) {
	t.Parallel()

	p := connect(t, postgres.Pooled, postgres.PoolConfig{
		MaxConns:          clients,
		MinConns:          0,
		MaxConnIdleTime:   200 * time.Millisecond,
		HealthCheckPeriod: 100 * time.Millisecond,
	})

	ctx := t.Context()

	errs := each(ctx, p, func(ctx context.Context, conn *pgxpool.Conn) error {
		return conn.Ping(ctx)
	})
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	if got := p.Stat().TotalConns(); got == 0 {
		t.Fatal("the pool holds no connection after use")
	}

	deadline := time.Now().Add(10 * time.Second)

	for p.Stat().TotalConns() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the idle pool still holds %d connections", p.Stat().TotalConns())
		}

		time.Sleep(50 * time.Millisecond)
	}
}
