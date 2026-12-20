package telemetry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/postgres"
	telemetry "go.vipengele.org/telemetry/core"
)

// Options returns the postgres.Connect options that trace a pool through t: the query tracer
// built over t's tracer and meter providers, set with postgres.WithQueryTracer. A disabled or nil t
// returns none, so the pool is built untraced and nothing is started.
//
// The tracer records the db.client.operation metrics of every statement, and a span per query,
// batch, copy, prepare, connect and acquire whose context holds a recording span, such as one
// telemetry.Span started; a statement run under no span is not traced. A span is named by the statement's leading keyword (SELECT) and
// carries no statement text, no argument, no prepared statement name (pgx derives it from the
// statement text) and no error text: an error is recorded as the Error status, its SQLSTATE and its
// type. A Postgres error quotes the value it rejects and pgx's encoding errors quote the argument,
// so error text would carry the arguments into the span. This holds only for the spans the tracer
// records: the span a caller runs the query under is the caller's own, and telemetry.Span records
// the text of any error its fn returns.
func Options(t *telemetry.Telemetry) []postgres.Option {
	if !t.Enabled() {
		return nil
	}

	return []postgres.Option{postgres.WithQueryTracer(newTracer(t.TracerProvider(), t.MeterProvider()))}
}

// RecordStats exports the statistics of pool through t's meter provider, read at each collection
// of t's metrics until t shuts down. It returns the error of registering the instruments. A
// disabled or nil t records nothing and returns nil. The statistics callbacks keep pool reachable
// until t shuts down and cannot be unregistered, so call it once per long-lived pool.
func RecordStats(t *telemetry.Telemetry, pool *pgxpool.Pool) error {
	if !t.Enabled() {
		return nil
	}

	if err := otelpgx.RecordStats(pool, otelpgx.WithStatsMeterProvider(t.MeterProvider())); err != nil {
		return fmt.Errorf("telemetry: pool statistics: %w", err)
	}

	return nil
}

// tracer is an otelpgx tracer that hands it no error text and no prepared statement name.
type tracer struct {
	*otelpgx.Tracer
}

// newTracer returns the tracer over tp and mp, with the statement text left out of every span.
// Leaving the statement out also leaves out the arguments, which otelpgx records only alongside it.
func newTracer(tp trace.TracerProvider, mp metric.MeterProvider) *tracer {
	return &tracer{otelpgx.NewTracer(
		otelpgx.WithTracerProvider(tp),
		otelpgx.WithMeterProvider(mp),
		otelpgx.WithDisableSQLStatementInAttributes(),
		otelpgx.WithSpanNameCtxFunc(operationName),
	)}
}

// operationName is the statement's leading keyword, upper-cased, without what follows it: otelpgx's
// default takes the first whitespace-separated word, which in SELECT'x' holds the literal. A
// statement with no leading keyword is otelpgx's UNKNOWN.
func operationName(ctx context.Context, stmt string) string {
	word := otelpgx.SQLOperationName(ctx, stmt)
	if i := strings.IndexFunc(word, func(r rune) bool { return !unicode.IsLetter(r) }); i >= 0 {
		word = word[:i]
	}

	if word == "" {
		return otelpgx.SQLOperationName(ctx, "")
	}

	return word
}

func (t *tracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TraceQueryEnd(ctx, conn, data)
}

func (t *tracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	data.Err = spanError(data.Err)
	t.Tracer.TraceBatchQuery(ctx, conn, data)
}

func (t *tracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TraceBatchEnd(ctx, conn, data)
}

func (t *tracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TraceCopyFromEnd(ctx, conn, data)
}

func (t *tracer) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	data.Name = ""
	return t.Tracer.TracePrepareStart(ctx, conn, data)
}

func (t *tracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TracePrepareEnd(ctx, conn, data)
}

func (t *tracer) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TraceConnectEnd(ctx, data)
}

func (t *tracer) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TraceAcquireEnd(ctx, pool, data)
}

// spanError is err without its text, for otelpgx to record. pgx.ErrNoRows, which otelpgx records as
// no error, context.Canceled and context.DeadlineExceeded are themselves. A Postgres error keeps its
// severity and SQLSTATE and loses its message, detail and every field that can quote data. Any other
// error becomes one whose text is its type.
func spanError(err error) error {
	var pgErr *pgconn.PgError

	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return pgx.ErrNoRows
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.As(err, &pgErr):
		return &pgconn.PgError{Severity: pgErr.Severity, SeverityUnlocalized: pgErr.SeverityUnlocalized, Code: pgErr.Code}
	default:
		return typeError{fmt.Sprintf("%T", err)}
	}
}

// typeError is an error whose text is the type of the error it stands for.
type typeError struct {
	typ string
}

func (e typeError) Error() string { return e.typ }
