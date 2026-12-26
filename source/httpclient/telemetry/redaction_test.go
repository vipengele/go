package telemetry

import (
	"bytes"
	"net"
	"net/http"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/httpclient"
)

// redactionCases are Filter without and with WithRedaction.
func redactionCases() map[string][]Option {
	return map[string][]Option{
		"without WithRedaction": nil,
		"with WithRedaction":    {WithRedaction(redaction.NewRedaction().HTTP())},
	}
}

// closedAddr returns an address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestFilterRecordsTheWholeURL(t *testing.T) {
	rec := newRecorder(t)
	srv := newHeaderServer(t, http.StatusOK)
	target := srv.URL + "/path?page=2"

	if err := send(t, chain(t, rec.filter()), target); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}

	_, s := rec.onlySpan()
	if v, _ := attr(s.Attributes, "url.full"); v != target {
		t.Errorf("url.full = %v, want %s", v, target)
	}
}

// The span of a failed request carries the error's text, the URL included, only with WithRedaction.
func TestFilterRecordsAFailedRequest(t *testing.T) {
	for name, opts := range redactionCases() {
		t.Run(name, func(t *testing.T) {
			rec := newRecorder(t)
			target := "https://" + closedAddr(t) + "/path?page=2"

			err := send(t, chain(t, rec.filter(opts...)), target)
			if err == nil {
				t.Fatal("RoundTrip to a closed port succeeded")
			}

			_, s := rec.onlySpan()
			if s.Status.Code != "Error" {
				t.Errorf("status = %q, want Error", s.Status.Code)
			}
			if v, _ := attr(s.Attributes, "error.type"); v != "*url.Error" {
				t.Errorf("error.type = %v, want *url.Error", v)
			}
			if opts == nil && s.Status.Description != "" {
				t.Errorf("status description = %q, want none", s.Status.Description)
			}
			if opts != nil && !strings.Contains(s.Status.Description, target) {
				t.Errorf("status description = %q, want it to name %s", s.Status.Description, target)
			}
		})
	}
}

// detailError is an error whose type is not a generic wrapper, so it names the exception.type.
type detailError struct{ msg string }

func (e *detailError) Error() string { return e.msg }

// Error text a Filter inside the chain gives the client span reaches the export only with
// WithRedaction, and then redacted by it; without it the span keeps the error's type alone.
func TestFilterRedactsTheErrorTextAnInnerFilterGivesTheSpan(t *testing.T) {
	const text = "lookup failed: Bearer secret-token-value"

	inner := httpclient.NewFilter("inner", httpclient.OrderAttempt, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			span := trace.SpanFromContext(req.Context())
			span.RecordError(&detailError{text})
			span.AddEvent("exception", trace.WithAttributes(attribute.String("exception.message", text)))
			span.SetStatus(codes.Error, text)
			return next.RoundTrip(req)
		})
	})

	for name, opts := range redactionCases() {
		t.Run(name, func(t *testing.T) {
			rec := newRecorder(t)
			srv := newHeaderServer(t, http.StatusOK)

			if err := send(t, chain(t, rec.filter(opts...), inner), srv.URL+"/"); err != nil {
				t.Fatalf("RoundTrip: %v", err)
			}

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
			for i, e := range s.Events {
				if _, ok := attr(e.Attributes, "exception.message"); ok != redacted {
					t.Errorf("event %d carries exception.message: %v, want %v", i, ok, redacted)
				}
			}
		})
	}
}
