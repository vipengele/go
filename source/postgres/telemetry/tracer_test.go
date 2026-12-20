package telemetry

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/codes"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.vipengele.org/postgres"
	telemetry "go.vipengele.org/telemetry/core"
)

const (
	// literalSentinel is a literal written in a statement's text.
	literalSentinel = "literalsentinel7c1e"

	// paramSentinel is the value of a statement's argument.
	paramSentinel = "paramsentinel4b9d"
)

// recordingTracer returns a tracer over a span recorder, and a context holding a recording parent
// span: otelpgx records a statement only under one.
func recordingTracer(t *testing.T) (*tracer, *tracetest.SpanRecorder, context.Context) {
	t.Helper()

	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	ctx, parent := tp.Tracer("test").Start(t.Context(), "parent")
	t.Cleanup(func() { parent.End() })

	return newTracer(tp, metricnoop.NewMeterProvider()), rec, ctx
}

// stdoutTelemetry returns an enabled Telemetry whose traces and metrics the stdout exporter writes
// to the returned buffer. Metrics are collected only when the Telemetry shuts down, so the buffer
// holds them all once it has.
func stdoutTelemetry(t *testing.T) (*telemetry.Telemetry, *bytes.Buffer) {
	t.Helper()

	cfg := telemetry.DefaultConfig()
	cfg.Enabled = true
	cfg.ServiceName = "postgres-telemetry-test"
	cfg.Exporter = telemetry.ExporterStdout
	cfg.Logs = false
	cfg.MetricsInterval = time.Hour

	var buf bytes.Buffer

	tel, err := telemetry.New(t.Context(), cfg, telemetry.WithWriter(&buf))
	if err != nil {
		t.Fatalf("telemetry.New: %v", err)
	}

	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	return tel, &buf
}

// exportedSpan is the part of a span the stdout exporter writes that a test reads.
type exportedSpan struct {
	Name string

	// Attributes holds one attribute per element, keyed by its name.
	Attributes []map[string]any

	Status struct {
		Code        string
		Description string
	}

	InstrumentationScope struct{ Name string }
}

// attr returns the value of the attribute key of s, nil when s has none.
func (s exportedSpan) attr(key string) any {
	for _, a := range s.Attributes {
		if v, ok := a[key]; ok {
			return v
		}
	}

	return nil
}

// exportedSpans decodes the spans otelpgx recorded in the stdout exporter's output, skipping the
// other spans and the metrics.
func exportedSpans(t *testing.T, out []byte) []exportedSpan {
	t.Helper()

	var spans []exportedSpan

	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var obj map[string]json.RawMessage

		err := dec.Decode(&obj)
		if errors.Is(err, io.EOF) {
			return spans
		}

		if err != nil {
			t.Fatalf("decode the exporter's output: %v", err)
		}

		if _, ok := obj["SpanContext"]; !ok {
			continue
		}

		var s exportedSpan
		raw, _ := json.Marshal(obj)
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("decode a span: %v", err)
		}

		if s.InstrumentationScope.Name == "github.com/exaring/otelpgx" {
			spans = append(spans, s)
		}
	}
}

// exportedPoint is the part of a metric data point the stdout exporter writes that a test reads.
type exportedPoint struct {
	Attributes map[string]any
	Value      float64
	Count      float64
}

// exportedPoints decodes the data points of the metric named name from every collection in the
// stdout exporter's output, skipping the spans and the other metrics.
func exportedPoints(t *testing.T, out []byte, name string) []exportedPoint {
	t.Helper()

	var points []exportedPoint

	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var obj struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name string
					Data struct{ DataPoints []exportedPoint }
				}
			}
		}

		err := dec.Decode(&obj)
		if errors.Is(err, io.EOF) {
			return points
		}

		if err != nil {
			t.Fatalf("decode the exporter's output: %v", err)
		}

		for _, sm := range obj.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Name == name {
					points = append(points, m.Data.DataPoints...)
				}
			}
		}
	}
}

// spanNamed returns the only span named name.
func spanNamed(t *testing.T, spans []exportedSpan, name string) exportedSpan {
	t.Helper()

	var found []exportedSpan

	for _, s := range spans {
		if s.Name == name {
			found = append(found, s)
		}
	}

	if len(found) != 1 {
		t.Fatalf("%d spans named %q, want 1; spans: %+v", len(found), name, spans)
	}

	return found[0]
}

// assertNoneContains fails t when the name, an attribute key or value, an event name or attribute,
// or the status description of a span contains one of secrets.
func assertNoneContains(t *testing.T, spans []sdktrace.ReadOnlySpan, secrets ...string) {
	t.Helper()

	for _, s := range spans {
		texts := []string{s.Name(), s.Status().Description}

		for _, a := range s.Attributes() {
			texts = append(texts, string(a.Key), a.Value.String())
		}

		for _, e := range s.Events() {
			texts = append(texts, e.Name)
			for _, a := range e.Attributes {
				texts = append(texts, string(a.Key), a.Value.String())
			}
		}

		for _, text := range texts {
			for _, secret := range secrets {
				if strings.Contains(text, secret) {
					t.Errorf("span %q carries %q in %q", s.Name(), secret, text)
				}
			}
		}
	}
}

func attr(s sdktrace.ReadOnlySpan, key string) (string, bool) {
	for _, a := range s.Attributes() {
		if string(a.Key) == key {
			return a.Value.String(), true
		}
	}

	return "", false
}

func TestOptionsDisabledReturnsNone(t *testing.T) {
	disabled, err := telemetry.New(t.Context(), telemetry.DefaultConfig())
	if err != nil {
		t.Fatalf("telemetry.New: %v", err)
	}

	for name, tel := range map[string]*telemetry.Telemetry{"disabled": disabled, "nil": nil} {
		t.Run(name, func(t *testing.T) {
			if opts := Options(tel); len(opts) != 0 {
				t.Errorf("Options returned %d options, want 0", len(opts))
			}

			// A nil pool proves RecordStats reads nothing from it.
			if err := RecordStats(tel, nil, postgres.Pooled); err != nil {
				t.Errorf("RecordStats = %v, want nil", err)
			}
		})
	}
}

func TestOptionsEnabledSetsTheTracer(t *testing.T) {
	tel, _ := stdoutTelemetry(t)

	opts := Options(tel)
	if len(opts) != 1 {
		t.Fatalf("Options returned %d options, want 1", len(opts))
	}

	pc := &pgxpool.Config{ConnConfig: &pgx.ConnConfig{}}
	opts[0](pc)

	tr := pc.ConnConfig.Tracer
	if tr == nil {
		t.Fatal("the option set no tracer")
	}

	for name, ok := range map[string]bool{
		"pgx.BatchTracer":       implements[pgx.BatchTracer](tr),
		"pgx.CopyFromTracer":    implements[pgx.CopyFromTracer](tr),
		"pgx.PrepareTracer":     implements[pgx.PrepareTracer](tr),
		"pgx.ConnectTracer":     implements[pgx.ConnectTracer](tr),
		"pgxpool.AcquireTracer": implements[pgxpool.AcquireTracer](tr),
	} {
		if !ok {
			t.Errorf("the tracer is not a %s", name)
		}
	}
}

func implements[I any](v any) bool {
	_, ok := v.(I)
	return ok
}

// The option's spans reach the Telemetry's exporter, so the tracer uses the Telemetry's tracer
// provider and not the OpenTelemetry global, whose default records nothing.
func TestOptionsTraceThroughTheTelemetry(t *testing.T) {
	tel, buf := stdoutTelemetry(t)

	pc := &pgxpool.Config{ConnConfig: &pgx.ConnConfig{}}
	Options(tel)[0](pc)
	tr := pc.ConnConfig.Tracer

	stmt := "SELECT $1::text, '" + literalSentinel + "'"

	err := telemetry.Span(telemetry.NewContext(t.Context(), tel), "parent", func(ctx context.Context) error {
		ctx = tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: stmt, Args: []any{paramSentinel}})
		tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("SELECT 1")})
		return nil
	})
	if err != nil {
		t.Fatalf("Span: %v", err)
	}

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	for _, secret := range []string{literalSentinel, paramSentinel, stmt} {
		if bytes.Contains(buf.Bytes(), []byte(secret)) {
			t.Errorf("the exported telemetry carries %q", secret)
		}
	}

	spanNamed(t, exportedSpans(t, buf.Bytes()), "SELECT")
}

func TestTracerRecordsNoStatementArgumentOrErrorText(t *testing.T) {
	tr, rec, ctx := recordingTracer(t)

	stmt := "SELECT $1::text::int, '" + literalSentinel + "'"
	args := []any{paramSentinel}
	pgErr := &pgconn.PgError{
		Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "22P02",
		Message: `invalid input syntax for type integer: "` + paramSentinel + `"`,
		Detail:  literalSentinel, Where: stmt, InternalQuery: stmt,
	}
	encodeErr := fmt.Errorf("failed to encode args[0]: %s", paramSentinel)

	qctx := tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: stmt, Args: args})
	tr.TraceQueryEnd(qctx, nil, pgx.TraceQueryEndData{Err: fmt.Errorf("query: %w", pgErr)})

	qctx = tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: stmt, Args: args})
	tr.TraceQueryEnd(qctx, nil, pgx.TraceQueryEndData{Err: encodeErr})

	bctx := tr.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{Batch: &pgx.Batch{}})
	tr.TraceBatchQuery(bctx, nil, pgx.TraceBatchQueryData{SQL: stmt, Args: args, Err: pgErr})
	tr.TraceBatchEnd(bctx, nil, pgx.TraceBatchEndData{Err: encodeErr})

	pctx := tr.TracePrepareStart(ctx, nil, pgx.TracePrepareStartData{Name: "stmtcache_" + literalSentinel, SQL: stmt})
	tr.TracePrepareEnd(pctx, nil, pgx.TracePrepareEndData{Err: pgErr})

	cctx := tr.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"t"}})
	tr.TraceCopyFromEnd(cctx, nil, pgx.TraceCopyFromEndData{Err: encodeErr})

	cctx = tr.TraceConnectStart(ctx, pgx.TraceConnectStartData{})
	tr.TraceConnectEnd(cctx, pgx.TraceConnectEndData{Err: encodeErr})

	actx := tr.TraceAcquireStart(ctx, nil, pgxpool.TraceAcquireStartData{})
	tr.TraceAcquireEnd(actx, nil, pgxpool.TraceAcquireEndData{Err: encodeErr})

	spans := rec.Ended()
	if len(spans) != 8 {
		t.Fatalf("%d spans ended, want 8", len(spans))
	}

	assertNoneContains(t, spans, literalSentinel, paramSentinel, stmt)

	for _, s := range spans {
		if s.Status().Code != codes.Error {
			t.Errorf("span %q status = %v, want Error", s.Name(), s.Status().Code)
		}
	}

	query := spans[0]
	if query.Name() != "SELECT" {
		t.Errorf("query span name = %q, want SELECT", query.Name())
	}

	if got, ok := attr(query, "pgx.sql_state"); !ok || got != "22P02" {
		t.Errorf("query span pgx.sql_state = %q, %t; want 22P02", got, ok)
	}

	if got := spans[1].Status().Description; got != "*errors.errorString" {
		t.Errorf("encode error status description = %q, want the error's type", got)
	}
}

func TestOperationNameIsARecognisedKeyword(t *testing.T) {
	for stmt, want := range map[string]string{
		"select 1":                                       "SELECT",
		"SELECT'" + literalSentinel + "'":                "SELECT",
		"SELECT'" + strings.Repeat("x", 1<<16) + "'":     "SELECT",
		"-- name: q\nINSERT INTO t":                      "INSERT",
		"-- name: q\rUPDATE t":                           "UPDATE",
		" \t/* a */ /* b */\ndelete FROM t":              "DELETE",
		"/* /* x */ " + literalSentinel + " */ SELECT 1": "SELECT",
		"/* /* x */ SELECT 1":                            "UNKNOWN",
		"/* x":                                           "UNKNOWN",
		"-- x":                                           "UNKNOWN",
		"checkpoint":                                     "CHECKPOINT",
		"analyse t":                                      "ANALYSE",
		"REASSIGN OWNED BY a TO b":                       "REASSIGN",
		"import foreign schema s from server x into s":   "IMPORT",
		"LOAD 'auto_explain'":                            "LOAD",
		"SECURITY LABEL ON TABLE t IS 'x'":               "SECURITY",
		"customeralias":                                  "UNKNOWN",
		"select_customer":                                "UNKNOWN",
		"SELECT1":                                        "UNKNOWN",
		"SELECT0":                                        "UNKNOWN",
		"SELECT9":                                        "UNKNOWN",
		"SELECTa":                                        "UNKNOWN",
		"SELECTz":                                        "UNKNOWN",
		"SELECTA":                                        "UNKNOWN",
		"SELECTZ":                                        "UNKNOWN",
		"SELECT\x80":                                     "UNKNOWN",
		"SELECT\x7f":                                     "SELECT",
		"SELECT@":                                        "SELECT",
		"SELECT[":                                        "SELECT",
		"SELECT`":                                        "SELECT",
		"SELECT{":                                        "SELECT",
		"SELECT/":                                        "SELECT",
		"SELECT:":                                        "SELECT",
		"--\nSELECT 1":                                   "SELECT",
		" \t\f\v":                                        "UNKNOWN",
		strings.Repeat("a", 40):                          "UNKNOWN",
		"(SELECT 1)":                                     "UNKNOWN",
		"":                                               "UNKNOWN",
	} {
		if got := operationName(t.Context(), stmt); got != want {
			t.Errorf("operationName(%q) = %q, want %q", stmt, got, want)
		}
	}
}

// Neither a literal written against the keyword nor the keyword itself is copied, whatever its size
// or case.
func TestOperationNameAllocatesNothing(t *testing.T) {
	for _, stmt := range []string{
		"SELECT'" + strings.Repeat("x", 1<<16) + "'",
		"select 1",
		strings.Repeat("x", 1<<16),
	} {
		if allocs := testing.AllocsPerRun(10, func() { operationName(t.Context(), stmt) }); allocs != 0 {
			t.Errorf("operationName allocates %v times, want 0", allocs)
		}
	}
}

func TestSpanErrorKeepsOnlyWhatCarriesNoData(t *testing.T) {
	pgErr := &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "23505", Message: paramSentinel, Detail: paramSentinel}

	if spanError(nil) != nil {
		t.Error("spanError(nil) is not nil")
	}

	for name, tc := range map[string]struct {
		err  error
		want error
	}{
		"no rows":     {fmt.Errorf("get %s: %w", paramSentinel, pgx.ErrNoRows), pgx.ErrNoRows},
		"sql no rows": {fmt.Errorf("get %s: %w", paramSentinel, sql.ErrNoRows), pgx.ErrNoRows},
		"canceled":    {fmt.Errorf("%s: %w", paramSentinel, context.Canceled), context.Canceled},
		"deadline":    {fmt.Errorf("%s: %w", paramSentinel, context.DeadlineExceeded), context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			if got := spanError(tc.err); got != tc.want {
				t.Errorf("spanError = %v, want %v", got, tc.want)
			}
		})
	}

	var got *pgconn.PgError
	if err := spanError(fmt.Errorf("wrap: %w", pgErr)); !errors.As(err, &got) {
		t.Fatalf("spanError of a Postgres error = %T, want *pgconn.PgError", err)
	}

	if got.Code != "23505" || got.Severity != "ERROR" || got.Message != "" || got.Detail != "" {
		t.Errorf("spanError of a Postgres error = %+v, want only its severity and code", got)
	}

	for _, code := range []string{"39000", "0A000", "0Z000", "22P0Z"} {
		var kept *pgconn.PgError
		if err := spanError(&pgconn.PgError{SeverityUnlocalized: "ERROR", Code: code}); !errors.As(err, &kept) || kept.Code != code {
			t.Errorf("spanError of a Postgres error with code %s = %#v, want the code kept", code, err)
		}
	}
}

// A Postgres error's code and severity reach the span only in the forms PostgreSQL sends them; the
// localized severity is server text and never does.
func TestSpanErrorRejectsAPostgresErrorOfAnotherForm(t *testing.T) {
	localized := spanError(&pgconn.PgError{Severity: "FEHLER " + paramSentinel, SeverityUnlocalized: "ERROR", Code: "23505"})

	var got *pgconn.PgError
	if !errors.As(localized, &got) || got.Severity != "ERROR" || got.SeverityUnlocalized != "ERROR" {
		t.Errorf("spanError of a localized Postgres error = %#v, want the unlocalized severity in both fields", localized)
	}

	for name, pgErr := range map[string]*pgconn.PgError{
		"short code":       {SeverityUnlocalized: "ERROR", Code: "2350"},
		"long code":        {SeverityUnlocalized: "ERROR", Code: "235050"},
		"lower-case code":  {SeverityUnlocalized: "ERROR", Code: "22p02"},
		"slash in code":    {SeverityUnlocalized: "ERROR", Code: "22/00"},
		"colon in code":    {SeverityUnlocalized: "ERROR", Code: "22:00"},
		"at sign in code":  {SeverityUnlocalized: "ERROR", Code: "22@00"},
		"bracket in code":  {SeverityUnlocalized: "ERROR", Code: "22[00"},
		"data in code":     {SeverityUnlocalized: "ERROR", Code: paramSentinel},
		"unknown class":    {SeverityUnlocalized: "ERROR", Code: "ZZ001"},
		"unassigned class": {SeverityUnlocalized: "ERROR", Code: "99000"},
		"unknown severity": {SeverityUnlocalized: paramSentinel, Code: "23505"},
		"no unlocalized":   {Severity: "ERROR", Code: "23505"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := spanError(pgErr); got != (typeError{"*pgconn.PgError"}) {
				t.Errorf("spanError = %#v, want the error's type", got)
			}
		})
	}
}

// A statement pgx runs by its prepared statement name reaches the tracer as that name.
func TestTracerNamesAStatementRunByNameUnknown(t *testing.T) {
	tr, rec, ctx := recordingTracer(t)

	qctx := tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "customerlookup"})
	tr.TraceQueryEnd(qctx, nil, pgx.TraceQueryEndData{})

	spans := rec.Ended()
	if len(spans) != 1 || spans[0].Name() != "UNKNOWN" {
		t.Fatalf("spans %v, want one named UNKNOWN", spans)
	}

	assertNoneContains(t, spans, "customerlookup")
}

// pgx returns from a COPY whose describe prepare fails without calling TraceCopyFromEnd, so the
// failed prepare ends the COPY span and records its metrics, once.
func TestTracerEndsACopyWhoseDescribeFails(t *testing.T) {
	tel, buf := stdoutTelemetry(t)

	pc := &pgxpool.Config{ConnConfig: &pgx.ConnConfig{}}
	Options(tel)[0](pc)
	tr, ok := pc.ConnConfig.Tracer.(*tracer)
	if !ok {
		t.Fatalf("the tracer is %T, want *tracer", pc.ConnConfig.Tracer)
	}

	ctx, parent := tel.TracerProvider().Tracer("test").Start(t.Context(), "parent")
	defer parent.End()

	cctx := tr.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"t"}})
	pctx := tr.TracePrepareStart(cctx, nil, pgx.TracePrepareStartData{SQL: "select from t"})
	tr.TracePrepareEnd(pctx, nil, pgx.TracePrepareEndData{Err: &pgconn.PgError{SeverityUnlocalized: "ERROR", Code: "42P01"}})
	tr.TraceCopyFromEnd(cctx, nil, pgx.TraceCopyFromEndData{})

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	var durations, errorCount float64

	for _, p := range exportedPoints(t, buf.Bytes(), "db.client.operation.duration") {
		if p.Attributes["pgx.operation.type"] == "copy" {
			durations += p.Count
		}
	}

	for _, p := range exportedPoints(t, buf.Bytes(), "db.client.operation.errors") {
		if p.Attributes["pgx.operation.type"] == "copy" {
			errorCount += p.Value
		}
	}

	if durations != 1 || errorCount != 1 {
		t.Errorf("copy duration count %v and error count %v, want 1 each", durations, errorCount)
	}

	span := spanNamed(t, exportedSpans(t, buf.Bytes()), "COPY")
	if span.Status.Code != "Error" {
		t.Errorf("COPY span status %+v, want Error", span.Status)
	}

	if got := span.attr("pgx.sql_state"); got != "42P01" {
		t.Errorf("COPY span pgx.sql_state = %v, want 42P01", got)
	}
}

func TestTracerCopySpanCarriesNoTableOrColumnName(t *testing.T) {
	tr, rec, ctx := recordingTracer(t)

	table := pgx.Identifier{"schemasentinel5e2a", "tablesentinel9f3c"}

	cctx := tr.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{TableName: table, ColumnNames: []string{"columnsentinel1d8b"}})
	tr.TraceCopyFromEnd(cctx, nil, pgx.TraceCopyFromEndData{CommandTag: pgconn.NewCommandTag("COPY 1")})

	spans := rec.Ended()
	if len(spans) != 1 || spans[0].Name() != "COPY" {
		t.Fatalf("spans %v, want one named COPY", spans)
	}

	assertNoneContains(t, spans, "schemasentinel5e2a", "tablesentinel9f3c", "columnsentinel1d8b")
}

// A failed batch statement and the failed batch it ends are counted in different series of
// db.client.operation.errors: the statement's carries its operation name, the batch's none. A
// statement run by its prepared name is counted under UNKNOWN.
func TestTracerCountsABatchStatementErrorApartFromTheBatch(t *testing.T) {
	tel, buf := stdoutTelemetry(t)

	pc := &pgxpool.Config{ConnConfig: &pgx.ConnConfig{}}
	Options(tel)[0](pc)
	tr, ok := pc.ConnConfig.Tracer.(pgx.BatchTracer)
	if !ok {
		t.Fatal("the tracer is not a pgx.BatchTracer")
	}

	ctx := tr.TraceBatchStart(t.Context(), nil, pgx.TraceBatchStartData{Batch: &pgx.Batch{}})
	tr.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "INSERT INTO t VALUES (1)", Err: errors.New("statement")})
	tr.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "customerlookup", Err: errors.New("statement")})
	tr.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{Err: errors.New("batch")})

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	got := map[any]float64{}

	for _, p := range exportedPoints(t, buf.Bytes(), "db.client.operation.errors") {
		if p.Attributes["pgx.operation.type"] == "batch" {
			got[p.Attributes["db.operation.name"]] = p.Value
		}
	}

	if want := map[any]float64{"INSERT": 1, "UNKNOWN": 1, nil: 1}; !maps.Equal(got, want) {
		t.Errorf("batch errors by db.operation.name = %v, want %v", got, want)
	}
}
