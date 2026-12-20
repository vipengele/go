package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.vipengele.org/commons/redaction"
	telemetry "go.vipengele.org/telemetry/core"
)

// A span a handler starts through telemetry.Span exports the error text redacted when the service
// builds the core with WithSpanErrorText and the Redaction it gives WithRedaction, as the server
// span does.
func TestWrapRedactsTheErrorTextOfAChildSpanWithSpanErrorText(t *testing.T) {
	red := redaction.NewRedaction().HTTP()
	rec := newRecorder(t, telemetry.WithSpanErrorText(redaction.New(red).Text))
	srv := build(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = telemetry.Span(r.Context(), "db", func(context.Context) error {
			return fmt.Errorf("lookup failed: Bearer secret-token-value: %w", errors.New("refused"))
		})
		w.WriteHeader(http.StatusOK)
	}))
	Wrap(rec.tel, srv, WithRedaction(red))

	serve(srv, httptest.NewRequest(http.MethodGet, "http://localhost/", nil))

	raw, spans := rec.spans()
	if len(spans) != 2 {
		t.Fatalf("exported %d spans, want the server span and its child:\n%s", len(spans), raw)
	}
	if bytes.Contains(raw, []byte("secret")) {
		t.Errorf("export holds the credential:\n%s", raw)
	}
	var sawChild bool
	for _, s := range spans {
		if s.Name != "db" {
			continue
		}
		sawChild = true
		if s.Status.Code != "Error" || !bytes.Contains([]byte(s.Status.Description), []byte("lookup failed")) {
			t.Errorf("child status = %+v, want an Error with the redacted text", s.Status)
		}
		var found bool
		for _, e := range s.Events {
			if v, ok := attr(e.Attributes, "exception.message"); ok {
				found = true
				if got, _ := v.(string); !bytes.Contains([]byte(got), []byte("lookup failed")) {
					t.Errorf("exception.message = %q, want the redacted text", got)
				}
			}
		}
		if !found {
			t.Errorf("child span has no exception.message: %+v", s.Events)
		}
	}
	if !sawChild {
		t.Errorf("no child span named db:\n%s", raw)
	}
}
