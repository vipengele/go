package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/codes"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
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
// to the returned buffer, which holds them all once the Telemetry is shut down.
func stdoutTelemetry(t *testing.T) (*telemetry.Telemetry, *bytes.Buffer) {
	t.Helper()

	cfg := telemetry.DefaultConfig()
	cfg.Enabled = true
	cfg.ServiceName = "postgres-telemetry-test"
	cfg.Exporter = telemetry.ExporterStdout
	cfg.Logs = false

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
			if err := RecordStats(tel, nil); err != nil {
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
		Severity: "ERROR", Code: "22P02",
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

func TestOperationNameIsTheLeadingKeyword(t *testing.T) {
	for stmt, want := range map[string]string{
		"select 1":                        "SELECT",
		"SELECT'" + literalSentinel + "'": "SELECT",
		"-- name: q\nINSERT INTO t":       "INSERT",
		"(SELECT 1)":                      "UNKNOWN",
		"":                                "UNKNOWN",
	} {
		if got := operationName(t.Context(), stmt); got != want {
			t.Errorf("operationName(%q) = %q, want %q", stmt, got, want)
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
		"no rows":  {fmt.Errorf("get %s: %w", paramSentinel, pgx.ErrNoRows), pgx.ErrNoRows},
		"canceled": {fmt.Errorf("%s: %w", paramSentinel, context.Canceled), context.Canceled},
		"deadline": {fmt.Errorf("%s: %w", paramSentinel, context.DeadlineExceeded), context.DeadlineExceeded},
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
}
