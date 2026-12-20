package telemetry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/postgres"
	telemetry "go.vipengele.org/telemetry/core"
)

// Options returns the postgres.Connect options that trace a pool through t: the query tracer
// built over t's tracer and meter providers, set with postgres.WithQueryTracer. A disabled or nil t
// returns none, so the pool is built untraced and nothing is started.
//
// The tracer records the db.client.operation duration and error metrics for each query, prepare,
// copy, connect and acquire, and for each batch as a whole, which carries no operation name; a
// batch statement only increments the error count, under its operation name. It records a span per
// query, batch, copy, prepare, connect and acquire whose context holds a recording span, such as
// one telemetry.Span started; a statement run under no span records no span. A span is named by the
// statement's command keyword when it is one the tracer recognises (SELECT), and UNKNOWN otherwise,
// so a statement run by its prepared statement name is UNKNOWN unless the name is itself a
// recognised keyword, which then names it. A query's name is read from the text passed to it, before a
// pgx QueryRewriter runs; a batch statement's name is read from the text the rewriter returns, since
// pgx rewrites queued statements before tracing them. A COPY span is named COPY and carries no table
// or column name. No span carries statement text, an argument, a prepared
// statement name (pgx derives it from the statement text) or error text: an error is recorded as
// the Error status, its SQLSTATE and its type. A Postgres error quotes the value it rejects and pgx's encoding errors quote the argument,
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
// of t's metrics until t shuts down. Every data point carries db.client.connection.pool.name, the
// pool's host:port/database, the same server address, port and database its spans carry, with no
// user or password, and postgres.role, the String of role. Only pools of the same role to the same
// host, port and database share a series, and then they collide in one series that describes
// neither: a gauge such as pgxpool.max_connections keeps one observation. It returns the error of
// registering the instruments. A disabled or nil t records nothing and returns nil. The statistics
// callbacks keep pool reachable until t shuts down and cannot be unregistered, so call it once per
// long-lived pool.
func RecordStats(t *telemetry.Telemetry, pool *pgxpool.Pool, role postgres.Role) error {
	if !t.Enabled() {
		return nil
	}

	err := otelpgx.RecordStats(pool,
		otelpgx.WithStatsMeterProvider(t.MeterProvider()),
		otelpgx.WithStatsAttributes(attribute.String("postgres.role", role.String())),
	)
	if err != nil {
		return fmt.Errorf("telemetry: pool statistics: %w", err)
	}

	return nil
}

// tracer is an otelpgx tracer that hands it no error text, no prepared statement name and no copy
// table or column name.
type tracer struct {
	*otelpgx.Tracer
}

// newTracer returns the tracer over tp and mp, with the statement text left out of every span.
// Leaving the statement out also leaves out the arguments, which otelpgx records only alongside it.
// The duration and error metrics of a query and a prepare carry its operation name as
// db.operation.name; those of a copy, a connect, an acquire and a batch as a whole carry none. A
// batch statement only increments the error count, under its operation name, so a failed batch
// statement and the failed batch it ends are counted in different series.
func newTracer(tp trace.TracerProvider, mp metric.MeterProvider) *tracer {
	return &tracer{otelpgx.NewTracer(
		otelpgx.WithTracerProvider(tp),
		otelpgx.WithMeterProvider(mp),
		otelpgx.WithDisableSQLStatementInAttributes(),
		otelpgx.WithSpanNameCtxFunc(operationName),
		otelpgx.WithMetricOperationName(operationName),
	)}
}

// operationName is the command keyword stmt starts with, upper-cased, when it is one of a fixed set,
// and UNKNOWN otherwise. It skips leading whitespace, -- comments and /* */ comments, which nest as
// they do in PostgreSQL; an unterminated comment is UNKNOWN. The keyword is the run of at most
// keywordLimit ASCII letters that follows, and a run that goes on into an identifier is UNKNOWN, so
// neither a literal written against the keyword nor a prepared statement name that is not a bare
// keyword can become the name. A prepared statement name, which pgx hands the tracer in place of
// the statement it runs, is read the same way, so a name that is a bare keyword names the span by
// that keyword: always one of the fixed set, never the name.
func operationName(_ context.Context, stmt string) string {
	const keywordLimit = 16

	start := skipLeadingComments(stmt)
	if start < 0 {
		return unknownOperation
	}

	end := start
	for end < len(stmt) && end-start < keywordLimit && isLetter(stmt[end]) {
		end++
	}

	if end < len(stmt) && continuesIdentifier(stmt[end]) {
		return unknownOperation
	}

	switch strings.ToUpper(stmt[start:end]) {
	case "SELECT":
		return "SELECT"
	case "INSERT":
		return "INSERT"
	case "UPDATE":
		return "UPDATE"
	case "DELETE":
		return "DELETE"
	case "MERGE":
		return "MERGE"
	case "WITH":
		return "WITH"
	case "VALUES":
		return "VALUES"
	case "TABLE":
		return "TABLE"
	case "COPY":
		return "COPY"
	case "CALL":
		return "CALL"
	case "DO":
		return "DO"
	case "BEGIN":
		return "BEGIN"
	case "START":
		return "START"
	case "COMMIT":
		return "COMMIT"
	case "END":
		return "END"
	case "ROLLBACK":
		return "ROLLBACK"
	case "ABORT":
		return "ABORT"
	case "SAVEPOINT":
		return "SAVEPOINT"
	case "RELEASE":
		return "RELEASE"
	case "PREPARE":
		return "PREPARE"
	case "EXECUTE":
		return "EXECUTE"
	case "DEALLOCATE":
		return "DEALLOCATE"
	case "SET":
		return "SET"
	case "RESET":
		return "RESET"
	case "SHOW":
		return "SHOW"
	case "LOCK":
		return "LOCK"
	case "LISTEN":
		return "LISTEN"
	case "NOTIFY":
		return "NOTIFY"
	case "UNLISTEN":
		return "UNLISTEN"
	case "DECLARE":
		return "DECLARE"
	case "FETCH":
		return "FETCH"
	case "MOVE":
		return "MOVE"
	case "CLOSE":
		return "CLOSE"
	case "DISCARD":
		return "DISCARD"
	case "EXPLAIN":
		return "EXPLAIN"
	case "ANALYZE":
		return "ANALYZE"
	case "ANALYSE":
		return "ANALYSE"
	case "VACUUM":
		return "VACUUM"
	case "TRUNCATE":
		return "TRUNCATE"
	case "CREATE":
		return "CREATE"
	case "ALTER":
		return "ALTER"
	case "DROP":
		return "DROP"
	case "GRANT":
		return "GRANT"
	case "REVOKE":
		return "REVOKE"
	case "COMMENT":
		return "COMMENT"
	case "REFRESH":
		return "REFRESH"
	case "REINDEX":
		return "REINDEX"
	case "CLUSTER":
		return "CLUSTER"
	case "CHECKPOINT":
		return "CHECKPOINT"
	case "REASSIGN":
		return "REASSIGN"
	case "IMPORT":
		return "IMPORT"
	case "LOAD":
		return "LOAD"
	case "SECURITY":
		return "SECURITY"
	default:
		return unknownOperation
	}
}

// unknownOperation names a span whose statement starts with no recognised command keyword.
const unknownOperation = "UNKNOWN"

// skipLeadingComments returns the offset in stmt of the first byte after its leading whitespace,
// -- comments and /* */ comments, or -1 when a comment is unterminated. A -- comment ends at a line
// break; a /* */ comment ends when every /* it holds is closed, as PostgreSQL's lexer nests them.
func skipLeadingComments(stmt string) int {
	i := 0

	for {
		for i < len(stmt) && isSpace(stmt[i]) {
			i++
		}

		switch {
		case strings.HasPrefix(stmt[i:], "--"):
			n := strings.IndexAny(stmt[i:], "\n\r")
			if n < 0 {
				return -1
			}

			i += n + 1
		case strings.HasPrefix(stmt[i:], "/*"):
			depth := 0

			for depth > 0 || strings.HasPrefix(stmt[i:], "/*") {
				switch {
				case i >= len(stmt):
					return -1
				case strings.HasPrefix(stmt[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(stmt[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
		default:
			return i
		}
	}
}

// isSpace reports whether b is whitespace to PostgreSQL's lexer.
func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}

func isLetter(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// continuesIdentifier reports whether b can follow a letter inside one PostgreSQL identifier: a
// letter, a digit, an underscore, a dollar sign or a byte of a non-ASCII character.
func continuesIdentifier(b byte) bool {
	return isLetter(b) || '0' <= b && b <= '9' || b == '_' || b == '$' || b >= 0x80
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

// copyStateKey is the context key of the *copyState of the COPY a context belongs to.
type copyStateKey struct{}

// copyState is the COPY a context belongs to: the context TraceCopyFromEnd ends it with, and
// whether it has ended. pgx describes the target table through Prepare, with a context derived from
// the COPY's, and when that prepare fails it returns without calling TraceCopyFromEnd, so
// TracePrepareEnd ends the COPY instead. A COPY runs on one connection, which runs its hooks one at
// a time, so the state needs no lock.
type copyState struct {
	ctx   context.Context
	ended bool
}

// TraceCopyFromStart hands otelpgx no table or column name, which would name the span and its
// db.collection.name, and names the span COPY.
func (t *tracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	data.TableName = nil
	data.ColumnNames = nil
	ctx = t.Tracer.TraceCopyFromStart(ctx, conn, data)
	trace.SpanFromContext(ctx).SetName("COPY")

	return context.WithValue(ctx, copyStateKey{}, &copyState{ctx: ctx})
}

// TraceCopyFromEnd ends the COPY unless TracePrepareEnd has ended it already, which would record
// its metrics twice.
func (t *tracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	if state, ok := ctx.Value(copyStateKey{}).(*copyState); ok && state.ended {
		return
	}

	data.Err = spanError(data.Err)
	t.Tracer.TraceCopyFromEnd(ctx, conn, data)
}

// TracePrepareStart hands otelpgx no statement name.
func (t *tracer) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	data.Name = ""

	return t.Tracer.TracePrepareStart(ctx, conn, data)
}

// TracePrepareEnd ends the prepare, and the COPY it describes when it failed.
func (t *tracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TracePrepareEnd(ctx, conn, data)

	if state, ok := ctx.Value(copyStateKey{}).(*copyState); ok && data.Err != nil && !state.ended {
		state.ended = true
		t.Tracer.TraceCopyFromEnd(state.ctx, conn, pgx.TraceCopyFromEndData{Err: data.Err})
	}
}

func (t *tracer) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TraceConnectEnd(ctx, data)
}

func (t *tracer) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	data.Err = spanError(data.Err)
	t.Tracer.TraceAcquireEnd(ctx, pool, data)
}

// spanError is err without its text, for otelpgx to record. An error matching pgx.ErrNoRows, which
// otelpgx records as no error, is pgx.ErrNoRows. An error matching sql.ErrNoRows, which pgx.ErrNoRows
// wraps and otelpgx records as no error, is pgx.ErrNoRows. context.Canceled and context.DeadlineExceeded are themselves. A
// Postgres error whose SQLSTATE is five digits or upper-case letters in one of PostgreSQL's classes
// and whose unlocalized severity is one PostgreSQL sends keeps those two and loses everything else:
// its message, its detail, every field that can quote data, and its localized severity, which is
// server-supplied text. Any other error, a Postgres error that fails those checks included, becomes
// one whose text is its type.
func spanError(err error) error {
	var pgErr *pgconn.PgError

	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, sql.ErrNoRows):
		return pgx.ErrNoRows
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.As(err, &pgErr) && isSQLState(pgErr.Code) && isSeverity(pgErr.SeverityUnlocalized):
		return &pgconn.PgError{Severity: pgErr.SeverityUnlocalized, SeverityUnlocalized: pgErr.SeverityUnlocalized, Code: pgErr.Code}
	default:
		return typeError{fmt.Sprintf("%T", err)}
	}
}

// isSQLState reports whether code is a SQLSTATE PostgreSQL can send: five digits or upper-case
// letters whose first two, its class, are one of the classes of PostgreSQL's error codes appendix.
// A code of any other class, which a PL/pgSQL RAISE can choose freely, becomes the error's type.
func isSQLState(code string) bool {
	if len(code) != 5 {
		return false
	}

	for i := range len(code) {
		if c := code[i]; ('0' > c || c > '9') && ('A' > c || c > 'Z') {
			return false
		}
	}

	switch code[:2] {
	case "00", "01", "02", "03", "08", "09", "0A", "0B", "0F", "0L", "0P", "0Z",
		"10", "20", "21", "22", "23", "24", "25", "26", "27", "28", "2B", "2D", "2F",
		"34", "38", "39", "3B", "3D", "3F", "40", "42", "44",
		"53", "54", "55", "57", "58", "72", "F0", "HV", "P0", "XX":
		return true
	default:
		return false
	}
}

// isSeverity reports whether severity is an unlocalized severity PostgreSQL sends.
func isSeverity(severity string) bool {
	switch severity {
	case "ERROR", "FATAL", "PANIC", "WARNING", "NOTICE", "DEBUG", "INFO", "LOG":
		return true
	default:
		return false
	}
}

// typeError is an error whose text is the type of the error it stands for.
type typeError struct {
	typ string
}

func (e typeError) Error() string { return e.typ }
