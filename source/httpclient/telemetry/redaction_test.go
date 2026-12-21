package telemetry

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"net/url"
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

// leaks are the userinfo and query values of the URLs the tests send.
func leaks() []string { return []string{"alice-userinfo", "pw-userinfo", "secret"} }

// withCredentials returns base with userinfo and a query carrying the values leaks names.
func withCredentials(t *testing.T, base string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("alice-userinfo", "pw-userinfo")
	u.Path = "/path"
	u.RawQuery = "token=secret-query-value"
	return u.String()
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

func assertNoLeak(t *testing.T, raw []byte) {
	t.Helper()
	for _, leak := range leaks() {
		if bytes.Contains(raw, []byte(leak)) {
			t.Errorf("export holds %q:\n%s", leak, raw)
		}
	}
}

// A URL's query and userinfo stay off the span with or without a Redaction: nothing redacts a
// name=value parameter without a Pattern rule, so the Filter keeps the query off altogether.
func TestFilterRecordsNoQueryValueOrUserinfo(t *testing.T) {
	for name, opts := range redactionCases() {
		t.Run(name, func(t *testing.T) {
			rec := newRecorder(t)
			srv := newHeaderServer(t, http.StatusOK)

			if err := send(t, chain(t, rec.filter(opts...)), withCredentials(t, srv.URL)); err != nil {
				t.Fatalf("RoundTrip: %v", err)
			}

			raw, s := rec.onlySpan()
			assertNoLeak(t, raw)
			if v, _ := attr(s.Attributes, "url.full"); v != srv.URL+"/path" {
				t.Errorf("url.full = %v, want %s/path", v, srv.URL)
			}
		})
	}
}

// A request that fails carries no userinfo or query value in any attribute, status description or
// event, and its error text only with WithRedaction.
func TestFilterRecordsAFailedRequestWithoutItsURLCredentials(t *testing.T) {
	for name, opts := range redactionCases() {
		t.Run(name, func(t *testing.T) {
			rec := newRecorder(t)

			err := send(t, chain(t, rec.filter(opts...)), withCredentials(t, "https://"+closedAddr(t)))
			if err == nil {
				t.Fatal("RoundTrip to a closed port succeeded")
			}

			raw, s := rec.onlySpan()
			assertNoLeak(t, raw)
			if s.Status.Code != "Error" {
				t.Errorf("status = %q, want Error", s.Status.Code)
			}
			if v, _ := attr(s.Attributes, "error.type"); v != "*url.Error" {
				t.Errorf("error.type = %v, want *url.Error", v)
			}
			redacted := opts != nil
			if got := s.Status.Description != ""; got != redacted {
				t.Errorf("status description = %q, want text: %v", s.Status.Description, redacted)
			}
		})
	}
}

// Without WithRedaction a Transport error quoting the whole URL reaches the span as its type alone.
func TestFilterRecordsOnlyTheTypeOfAnErrorQuotingTheURL(t *testing.T) {
	rec := newRecorder(t)
	engine := httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: errors.New("refused")}
	})
	tr, err := httpclient.NewChain(engine, rec.filter())
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}

	if err := send(t, tr, withCredentials(t, "https://example.test")); err == nil {
		t.Fatal("RoundTrip succeeded, want the engine's error")
	} else if !strings.Contains(err.Error(), "secret") {
		t.Fatalf("engine error %q does not quote the URL the engine received", err)
	}

	raw, s := rec.onlySpan()
	assertNoLeak(t, raw)
	if s.Status.Description != "" {
		t.Errorf("status description = %q, want none", s.Status.Description)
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
