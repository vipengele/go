package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.vipengele.org/postgres"
	telemetry "go.vipengele.org/telemetry/core"
)

// The TestDB tests need the database of ../testdata/compose.yaml and skip without it.

const (
	// directEnv names the variable holding the URL of the direct endpoint: Postgres itself.
	directEnv = "POSTGRES_TEST_DIRECT_URL"

	// pooledEnv names the variable holding the URL of the pooled endpoint: PgBouncer in transaction
	// mode in front of the same database.
	pooledEnv = "POSTGRES_TEST_POOLED_URL"
)

// databaseURLs returns the direct and the pooled URL, and skips t when either variable is unset or
// empty. A skipped test exits 0, so whatever runs these tests to gate a change checks that none
// skipped.
func databaseURLs(t testing.TB) (direct, pooled string) {
	t.Helper()

	direct, pooled = os.Getenv(directEnv), os.Getenv(pooledEnv)
	if direct == "" || pooled == "" {
		t.Skipf("%s and %s are not both set; see ../testdata/compose.yaml", directEnv, pooledEnv)
	}

	return direct, pooled
}

// eachRole runs fn on a pool of each role over the test database, built with Options(tel) and
// closed when the subtest ends.
func eachRole(t *testing.T, tel *telemetry.Telemetry, fn func(t *testing.T, pool *pgxpool.Pool)) {
	t.Helper()

	direct, pooled := databaseURLs(t)
	cfg := postgres.Config{Direct: direct, Pooled: pooled}

	for _, role := range []postgres.Role{postgres.Pooled, postgres.Direct} {
		t.Run(role.String(), func(t *testing.T) {
			pool, err := postgres.Connect(t.Context(), cfg, role, Options(tel)...)
			if err != nil {
				t.Fatalf("Connect(%s): %v", role, err)
			}

			defer pool.Close()

			fn(t, pool)
		})
	}
}

// traced runs fn under a recording span of tel, as a caller's request is, and returns fn's error.
// The span ends without the error, whose text telemetry.Span would record on it.
func traced(t *testing.T, tel *telemetry.Telemetry, fn func(ctx context.Context) error) error {
	t.Helper()

	var fnErr error

	_ = telemetry.Span(telemetry.NewContext(t.Context(), tel), "parent", func(ctx context.Context) error {
		fnErr = fn(ctx)
		return nil
	})

	return fnErr
}

// assertExportedNone fails t when the exported telemetry in out holds one of secrets anywhere: in
// a span's name, attributes, events or status, or in a metric.
func assertExportedNone(t *testing.T, out []byte, secrets ...string) {
	t.Helper()

	for _, secret := range secrets {
		if bytes.Contains(out, []byte(secret)) {
			t.Errorf("the exported telemetry carries %q", secret)
		}
	}
}

func TestDBQuerySpanCarriesNoStatementOrArgument(t *testing.T) {
	tel, buf := stdoutTelemetry(t)

	stmt := "SELECT $1::text || '" + literalSentinel + "'"

	eachRole(t, tel, func(t *testing.T, pool *pgxpool.Pool) {
		var got string

		err := traced(t, tel, func(ctx context.Context) error {
			return pool.QueryRow(ctx, stmt, paramSentinel).Scan(&got)
		})
		if err != nil {
			t.Fatalf("query: %v", err)
		}

		if got != paramSentinel+literalSentinel {
			t.Fatalf("query returned %q, want the argument and the literal", got)
		}
	})

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	assertExportedNone(t, buf.Bytes(), literalSentinel, paramSentinel, stmt)

	spans := exportedSpans(t, buf.Bytes())

	var queries int

	// The query span is the SELECT span carrying the rows the statement affected; pgx also traces
	// the statement's describe or prepare under the same name.
	for _, s := range spans {
		if s.Name != "SELECT" || s.attr("pgx.rows_affected") == nil {
			continue
		}

		queries++

		if s.Status.Code == "Error" {
			t.Errorf("query span status = %+v, want no error", s.Status)
		}
	}

	if queries != 2 {
		t.Errorf("%d SELECT spans, want one per role; spans: %+v", queries, spans)
	}
}

// A Postgres error quotes the value it rejects, so a failed statement's span would carry its
// argument through the error text.
func TestDBErrorSpanCarriesNoErrorText(t *testing.T) {
	tel, buf := stdoutTelemetry(t)

	stmt := "SELECT $1::text::int, '" + literalSentinel + "'"

	eachRole(t, tel, func(t *testing.T, pool *pgxpool.Pool) {
		err := traced(t, tel, func(ctx context.Context) error {
			var n int
			var s string
			return pool.QueryRow(ctx, stmt, paramSentinel).Scan(&n, &s)
		})

		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22P02" {
			t.Fatalf("query error = %v, want SQLSTATE 22P02", err)
		}

		if !strings.Contains(err.Error(), paramSentinel) {
			t.Fatalf("query error %q does not quote the argument, so it proves nothing", err)
		}
	})

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	assertExportedNone(t, buf.Bytes(), literalSentinel, paramSentinel, stmt, "invalid input syntax")

	spans := exportedSpans(t, buf.Bytes())

	var failed int

	// The failed query span is the SELECT span carrying the error's SQLSTATE; pgx also traces the
	// statement's describe or prepare under the same name.
	for _, s := range spans {
		if s.Name != "SELECT" || s.attr("pgx.sql_state") == nil {
			continue
		}

		failed++

		if state := s.attr("pgx.sql_state"); state != "22P02" {
			t.Errorf("query span pgx.sql_state = %v, want 22P02", state)
		}

		if s.Status.Code != "Error" || s.Status.Description != "ERROR:  (SQLSTATE 22P02)" {
			t.Errorf("query span status = %+v, want Error with the severity and SQLSTATE alone", s.Status)
		}
	}

	if failed != 2 {
		t.Errorf("%d failed SELECT spans, want one per role; spans: %+v", failed, spans)
	}
}

// A statement run by its prepared statement name reaches the tracer as that name, which must not
// name the span or the metric operation.
func TestDBStatementRunByNameIsUnknown(t *testing.T) {
	tel, buf := stdoutTelemetry(t)

	direct, pooled := databaseURLs(t)

	// A named prepared statement lives in one session, so it runs on the direct endpoint.
	pool, err := postgres.Connect(t.Context(), postgres.Config{Direct: direct, Pooled: pooled}, postgres.Direct, Options(tel)...)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	defer pool.Close()

	const name = "customerlookup"

	err = traced(t, tel, func(ctx context.Context) error {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}

		defer conn.Release()

		if _, err := conn.Conn().Prepare(ctx, name, "SELECT 1"); err != nil {
			return err
		}

		var one int
		if err := conn.QueryRow(ctx, name).Scan(&one); err != nil {
			return err
		}

		b := &pgx.Batch{}
		b.Queue(name)

		return conn.SendBatch(ctx, b).Close()
	})
	if err != nil {
		t.Fatalf("query: %v", err)
	}

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	assertExportedNone(t, buf.Bytes(), name)

	var queries, batchQueries int

	// A query span carries the rows the statement affected; a batch statement's span does not.
	for _, s := range exportedSpans(t, buf.Bytes()) {
		switch {
		case s.Name != "UNKNOWN":
		case s.attr("pgx.rows_affected") != nil:
			queries++
		default:
			batchQueries++
		}
	}

	if queries != 1 || batchQueries != 1 {
		t.Errorf("%d query and %d batch statement spans named UNKNOWN, want 1 of each", queries, batchQueries)
	}

	points := exportedPoints(t, buf.Bytes(), "db.client.operation.duration")

	var queryPoints int

	for _, p := range points {
		if p.Attributes["pgx.operation.type"] != "query" {
			continue
		}

		queryPoints++

		if op := p.Attributes["db.operation.name"]; op != "UNKNOWN" {
			t.Errorf("query duration data point db.operation.name = %v, want UNKNOWN", op)
		}
	}

	if queryPoints == 0 {
		t.Errorf("no query duration data point; data points: %+v", points)
	}
}

// pgx describes a COPY's table through a prepare and, when that fails, returns without ending the
// COPY's trace.
func TestDBCopyDescribeFailureEndsCopySpan(t *testing.T) {
	tel, buf := stdoutTelemetry(t)

	const table = "copytablesentinel3a7f"

	eachRole(t, tel, func(t *testing.T, pool *pgxpool.Pool) {
		err := traced(t, tel, func(ctx context.Context) error {
			_, err := pool.CopyFrom(ctx, pgx.Identifier{table}, []string{"n"}, pgx.CopyFromRows([][]any{{1}}))
			return err
		})

		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
			t.Fatalf("CopyFrom error = %v, want SQLSTATE 42P01", err)
		}
	})

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	assertExportedNone(t, buf.Bytes(), table)

	var copies int

	for _, s := range exportedSpans(t, buf.Bytes()) {
		if s.Name != "COPY" {
			continue
		}

		copies++

		if s.Status.Code != "Error" {
			t.Errorf("COPY span status = %+v, want Error", s.Status)
		}
	}

	if copies != 2 {
		t.Errorf("%d COPY spans, want one per role", copies)
	}
}

func TestDBRecordStatsExportsPoolMetrics(t *testing.T) {
	tel, buf := stdoutTelemetry(t)

	direct, pooled := databaseURLs(t)
	cfg := postgres.Config{Direct: direct, Pooled: pooled}

	roles := []postgres.Role{postgres.Pooled, postgres.Direct}
	names := make(map[postgres.Role]string, len(roles))

	for _, role := range roles {
		pool, err := postgres.Connect(t.Context(), cfg, role)
		if err != nil {
			t.Fatalf("Connect(%s): %v", role, err)
		}

		defer pool.Close()

		cc := pool.Config().ConnConfig
		names[role] = fmt.Sprintf("%s:%d/%s", cc.Host, cc.Port, cc.Database)

		if err := RecordStats(tel, pool, role); err != nil {
			t.Fatalf("RecordStats(%s): %v", role, err)
		}

		if err := pool.Ping(t.Context()); err != nil {
			t.Fatalf("Ping(%s): %v", role, err)
		}
	}

	// The shutdown's final collection reads the pools' statistics while the pools are open.
	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	points := exportedPoints(t, buf.Bytes(), "pgxpool.acquires")

	for _, role := range roles {
		var seen int

		var acquires float64

		for _, p := range points {
			if p.Attributes["postgres.role"] != role.String() {
				continue
			}

			seen++

			if p.Attributes["db.client.connection.pool.name"] != names[role] {
				t.Errorf("pgxpool.acquires data point %+v, want pool name %q", p, names[role])
			}

			acquires = max(acquires, p.Value)
		}

		if seen == 0 {
			t.Errorf("no pgxpool.acquires data point has postgres.role %q; data points: %+v", role, points)
		}

		if acquires < 1 {
			t.Errorf("pgxpool.acquires of role %s = %v after a Ping, want at least 1", role, acquires)
		}
	}
}
