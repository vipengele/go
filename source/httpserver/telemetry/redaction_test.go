package telemetry

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/commons/redaction"
)

// redactionCases are Wrap without and with WithRedaction.
func redactionCases() map[string][]Option {
	return map[string][]Option{
		"without WithRedaction": nil,
		"with WithRedaction":    {WithRedaction(redaction.NewRedaction().HTTP())},
	}
}

// A URL's query and userinfo stay off the span with or without a Redaction: nothing redacts a
// name=value parameter without a Pattern rule, so the wrapper keeps the query off altogether.
func TestWrapRecordsNoQueryValueOrUserinfo(t *testing.T) {
	for name, opts := range redactionCases() {
		t.Run(name, func(t *testing.T) {
			for _, host := range []string{"localhost", "user:pass-userinfo@localhost"} {
				rec := newRecorder(t)
				srv := build(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
				}))
				Wrap(rec.tel, srv, opts...)

				req := httptest.NewRequest(http.MethodGet,
					"http://user:pass-userinfo@localhost/path?token=secret-query-value", nil)
				req.Host = host
				serve(srv, req)

				raw, s := rec.onlySpan()
				for _, leak := range []string{"secret", "pass"} {
					if bytes.Contains(raw, []byte(leak)) {
						t.Errorf("Host %q: export holds %q:\n%s", host, leak, raw)
					}
				}
				if v, _ := attr(s.Attributes, "url.path"); v != "/path" {
					t.Errorf("Host %q: url.path = %v, want /path", host, v)
				}
				if _, ok := attr(s.Attributes, "url.query"); ok {
					t.Errorf("Host %q: span carries url.query: %+v", host, s.Attributes)
				}
			}
		})
	}
}

// detailError is an error whose type is not a generic wrapper, so it names the exception.type.
type detailError struct{ msg string }

func (e *detailError) Error() string { return e.msg }

// Error text a handler gives the request's span reaches the export only with WithRedaction, and
// then redacted by it; without it the span keeps the error's type alone.
func TestWrapRedactsTheErrorTextAHandlerGivesTheSpan(t *testing.T) {
	const text = "lookup failed: Bearer secret-token-value"

	for name, opts := range redactionCases() {
		t.Run(name, func(t *testing.T) {
			rec := newRecorder(t)
			srv := build(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				span := trace.SpanFromContext(r.Context())
				span.RecordError(&detailError{text})
				span.AddEvent("exception", trace.WithAttributes(attribute.String("exception.message", text)))
				span.SetStatus(codes.Error, text)
				w.WriteHeader(http.StatusOK)
			}))
			Wrap(rec.tel, srv, opts...)

			serve(srv, httptest.NewRequest(http.MethodGet, "http://localhost/", nil))

			raw, s := rec.onlySpan()
			if bytes.Contains(raw, []byte("secret")) {
				t.Errorf("export holds the credential:\n%s", raw)
			}
			if s.Status.Code != "Error" {
				t.Errorf("status = %q, want Error", s.Status.Code)
			}
			if len(s.Events) != 2 {
				t.Fatalf("span has %d events, want 2: %+v", len(s.Events), s.Events)
			}
			if v, _ := attr(s.Events[0].Attributes, "exception.type"); v != "*telemetry.detailError" {
				t.Errorf("exception.type = %v, want *telemetry.detailError", v)
			}

			redacted := opts != nil
			if got := bytes.Contains(raw, []byte("lookup failed")); got != redacted {
				t.Errorf("export holds the error text: %v, want %v:\n%s", got, redacted, raw)
			}
			if redacted && s.Status.Description == "" {
				t.Error("status description is empty, want the redacted error text")
			}
			if !redacted && s.Status.Description != "" {
				t.Errorf("status description = %q, want none", s.Status.Description)
			}
			for i, e := range s.Events {
				if _, ok := attr(e.Attributes, "exception.message"); ok != redacted {
					t.Errorf("event %d carries exception.message: %v, want %v", i, ok, redacted)
				}
			}
		})
	}
}
