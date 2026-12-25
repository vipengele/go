package httpserver_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
)

// testHandler is an ErrorHandler whose every part is a field.
type testHandler struct {
	order   int
	handles func(*http.Request, *httpserver.Rejection) bool
	handle  func(*http.Request, *httpserver.Rejection, *httpserver.Response)
}

func (h testHandler) Order() int { return h.order }

func (h testHandler) Handles(r *http.Request, rej *httpserver.Rejection) bool {
	if h.handles == nil {
		return true
	}
	return h.handles(r, rej)
}

func (h testHandler) Handle(r *http.Request, rej *httpserver.Rejection, resp *httpserver.Response) {
	if h.handle != nil {
		h.handle(r, rej, resp)
	}
}

// answering returns a handler of order that answers every rejection with status and body.
func answering(order, status int, body string) testHandler {
	return testHandler{order: order, handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
		resp.Status(status)
		resp.Body("text/plain", []byte(body))
	}}
}

// rejecting is a handler that answers every request by rejecting it with rej.
func rejecting(rej httpserver.Rejection) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := rej
		httpserver.Reject(w, r, &c)
	})
}

// serveBuilt builds b and serves it one GET of /x.
func serveBuilt(t *testing.T, b *httpserver.Builder) *httptest.ResponseRecorder {
	t.Helper()
	srv, err := b.Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Host = "127.0.0.1"
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	return rec
}

func notFound() httpserver.Rejection {
	return httpserver.Rejection{Status: http.StatusNotFound, Code: "not_found", Message: "no such job"}
}

func TestBuiltInHandlerWritesTheEnvelopeOfEveryCode(t *testing.T) {
	codes := []httpserver.Code{
		httpserver.CodeInternal, httpserver.CodeHostNotAllowed, httpserver.CodeOriginNotAllowed,
		httpserver.CodeUnauthenticated, httpserver.CodeUnauthorized, httpserver.CodeBodyTooLarge,
		httpserver.CodeBadRequest, httpserver.CodeUnsupportedMediaType,
		httpserver.CodeNotFound, httpserver.CodeMethodNotAllowed,
	}
	for _, code := range codes {
		got := serveBuilt(t, httpserver.New(rejecting(httpserver.Rejection{
			Status: http.StatusTeapot, Code: code, Message: "a message", Err: errors.New("secret cause"),
			Errors: []httpserver.FieldError{{In: "query", Path: "limit", Message: "field message"}},
		})))

		// The exact body: the envelope carries no field errors.
		assertBuiltIn(t, got, http.StatusTeapot, string(code), "a message")
		if strings.Contains(got.Body.String(), "secret cause") {
			t.Errorf("%s: body carries the cause: %q", code, got.Body)
		}
	}
}

func TestWireCodes(t *testing.T) {
	want := map[httpserver.Code]string{
		httpserver.CodeInternal:             "internal_error",
		httpserver.CodeHostNotAllowed:       "misdirected_request",
		httpserver.CodeOriginNotAllowed:     "forbidden_origin",
		httpserver.CodeUnauthenticated:      "unauthorized",
		httpserver.CodeUnauthorized:         "forbidden",
		httpserver.CodeBodyTooLarge:         "body_too_large",
		httpserver.CodeBadRequest:           "bad_request",
		httpserver.CodeUnsupportedMediaType: "unsupported_media_type",
		httpserver.CodeNotFound:             "not_found",
		httpserver.CodeMethodNotAllowed:     "method_not_allowed",
	}
	for code, s := range want {
		if string(code) != s {
			t.Errorf("code %q, want %q", code, s)
		}
	}
}

func TestHandlersAreTriedInOrderWithTiesByRegistration(t *testing.T) {
	rec := serveBuilt(t, httpserver.New(rejecting(notFound())).
		ErrorHandler(answering(5, http.StatusTeapot, "five")).
		ErrorHandler(answering(1, http.StatusTeapot, "first one")).
		ErrorHandler(answering(1, http.StatusTeapot, "second one")))

	if got := rec.Body.String(); got != "first one" {
		t.Errorf("body = %q, want %q", got, "first one")
	}
}

func TestADecliningHandlerPassesToTheNext(t *testing.T) {
	var seen []string
	declining := testHandler{order: 0, handles: func(*http.Request, *httpserver.Rejection) bool {
		seen = append(seen, "declining")
		return false
	}}
	rec := serveBuilt(t, httpserver.New(rejecting(notFound())).
		ErrorHandler(declining).
		ErrorHandler(answering(1, http.StatusGone, "gone")))

	if rec.Code != http.StatusGone || rec.Body.String() != "gone" {
		t.Errorf("got %d %q, want 410 %q", rec.Code, rec.Body, "gone")
	}
	if len(seen) != 1 {
		t.Errorf("declining handler asked %d times, want 1", len(seen))
	}
}

func TestEveryHandlerDecliningLeavesTheBuiltIn(t *testing.T) {
	declining := testHandler{handles: func(*http.Request, *httpserver.Rejection) bool { return false }}
	rec := serveBuilt(t, httpserver.New(rejecting(notFound())).ErrorHandler(declining))

	assertBuiltIn(t, rec, http.StatusNotFound, "not_found", "no such job")
}

func TestTheKitSetsNoStoreAndTheRequiredHeadersAfterHandle(t *testing.T) {
	rej := httpserver.Rejection{
		Status: http.StatusUnauthorized, Code: httpserver.CodeUnauthenticated, Message: "m",
		Header: http.Header{"Www-Authenticate": {"Bearer"}, "Content-Type": {"text/evil"}},
	}
	h := testHandler{handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
		resp.Status(http.StatusForbidden)
		resp.Header().Set("Cache-Control", "max-age=60")
		resp.Header().Set("WWW-Authenticate", "Basic")
		resp.Header().Set("X-Custom", "kept")
		resp.Body("application/json", []byte(`{}`))
	}}
	rec := serveBuilt(t, httpserver.New(rejecting(rej)).ErrorHandler(h))

	for k, v := range map[string]string{
		"Cache-Control":    "no-store",
		"Www-Authenticate": "Bearer",
		"X-Custom":         "kept",
		"Content-Type":     "application/json",
		"Content-Length":   "2",
	} {
		if got := rec.Header().Values(k); len(got) != 1 || got[0] != v {
			t.Errorf("%s = %q, want [%q]", k, got, v)
		}
	}
	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
}

func TestTheKitSetsNosniffWhateverTheHandlerAnswers(t *testing.T) {
	html := testHandler{handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
		resp.Header().Set("X-Content-Type-Options", "")
		resp.Body("text/html", []byte("<p>oops</p>"))
	}}
	panicking := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	rejected := rejecting(httpserver.Rejection{Status: http.StatusNotFound, Code: "not_found", Message: "m"})

	for name, next := range map[string]http.Handler{"Recover": panicking, "Reject": rejected} {
		rec := serveBuilt(t, httpserver.New(next).Logger(logging.Discard()).ErrorHandler(html))
		if got := rec.Header().Values("X-Content-Type-Options"); len(got) != 1 || got[0] != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want [nosniff]", name, got)
		}
	}
}

func TestARedirectGetsNoStoreButNotTheRequiredHeaders(t *testing.T) {
	rej := httpserver.Rejection{
		Status: http.StatusUnauthorized, Code: httpserver.CodeUnauthenticated,
		Header: http.Header{"Www-Authenticate": {"Bearer"}},
	}
	h := testHandler{handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
		resp.Status(http.StatusSeeOther)
		resp.Header().Set("Location", "/login")
	}}
	rec := serveBuilt(t, httpserver.New(rejecting(rej)).ErrorHandler(h))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Errorf("got %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "" {
		t.Errorf("WWW-Authenticate = %q, want none", got)
	}
}

func TestAHandlerMutatingItsRejectionChangesNothingTheKitMerges(t *testing.T) {
	rej := httpserver.Rejection{
		Status: http.StatusUnauthorized, Code: httpserver.CodeUnauthenticated, Message: "m",
		Header: http.Header{"Www-Authenticate": {"Bearer"}},
	}
	mutate := func(rej *httpserver.Rejection) {
		rej.Header.Set("WWW-Authenticate", "Basic")
		rej.Header.Del("WWW-Authenticate")
		rej.Header = nil
		rej.Status = http.StatusTeapot
		rej.Code = "changed"
	}
	declining := testHandler{order: 0, handles: func(_ *http.Request, rej *httpserver.Rejection) bool {
		mutate(rej)
		return false
	}}
	mutating := testHandler{order: 1, handle: func(_ *http.Request, rej *httpserver.Rejection, resp *httpserver.Response) {
		mutate(rej)
		resp.Status(-1)
	}}
	logger, logs := testLogger()
	rec := serveBuilt(t, httpserver.New(rejecting(rej)).Logger(logger).ErrorHandler(declining).ErrorHandler(mutating))

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}
	if got := rec.Header().Values("WWW-Authenticate"); len(got) != 1 || got[0] != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want [Bearer]", got)
	}
	if !strings.Contains(logs.String(), "invalid status") {
		t.Errorf("log %q does not report the invalid status", logs)
	}
}

func TestAHandlerMutatingItsFieldErrorsAffectsNoOtherHandler(t *testing.T) {
	rej := notFound()
	rej.Errors = []httpserver.FieldError{{In: "query", Path: "limit", Message: "original"}}
	declining := testHandler{order: 0, handles: func(_ *http.Request, rej *httpserver.Rejection) bool {
		rej.Errors[0].Message = "changed by Handles"
		return false
	}}
	var seen string
	reading := testHandler{order: 1, handle: func(_ *http.Request, rej *httpserver.Rejection, _ *httpserver.Response) {
		seen = rej.Errors[0].Message
	}}
	serveBuilt(t, httpserver.New(rejecting(rej)).ErrorHandler(declining).ErrorHandler(reading))

	if seen != "original" || rej.Errors[0].Message != "original" {
		t.Errorf("next handler saw %q, the raiser holds %q, want %q", seen, rej.Errors[0].Message, "original")
	}
}

func TestRejectionErrorLeavesFieldErrorsOut(t *testing.T) {
	rej := notFound()
	rej.Errors = []httpserver.FieldError{{In: "body", Path: "/name", Message: "quoted input"}}

	if got, want := rej.Error(), "404 not_found: no such job"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestAStatusOutsideTheFinalRangeFallsBackToTheRejections(t *testing.T) {
	for _, status := range []int{100, 103, 199, 600, 999} {
		logger, logs := testLogger()
		rec := serveBuilt(t, httpserver.New(rejecting(notFound())).Logger(logger).
			ErrorHandler(answering(0, status, "body")))

		if rec.Code != http.StatusNotFound || rec.Body.String() != "body" {
			t.Errorf("%d: got %d %q, want 404 %q", status, rec.Code, rec.Body, "body")
		}
		if !strings.Contains(logs.String(), "invalid status") {
			t.Errorf("%d: log %q does not report the invalid status", status, logs)
		}
	}
}

func TestAPanickingHandlerIsAnsweredByTheBuiltIn(t *testing.T) {
	want := envelopeJSON("not_found", "no such job")

	panicking := map[string]testHandler{
		"Handles": {handles: func(*http.Request, *httpserver.Rejection) bool { panic("in handles") }},
		"Handle": {handle: func(_ *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
			resp.Status(http.StatusTeapot)
			resp.Header().Set("X-Partial", "1")
			panic("in handle")
		}},
	}
	for name, h := range panicking {
		logger, logs := testLogger()
		rec := serveBuilt(t, httpserver.New(rejecting(notFound())).Logger(logger).
			ErrorHandler(h).
			ErrorHandler(answering(1, http.StatusGone, "never reached")))

		if rec.Code != http.StatusNotFound || rec.Body.String() != want {
			t.Errorf("%s: got %d %q, want 404 %q", name, rec.Code, rec.Body, want)
		}
		if rec.Header().Get("X-Partial") != "" {
			t.Errorf("%s: X-Partial of the panicking handler was written", name)
		}
		if !strings.Contains(logs.String(), "http error handler panic") {
			t.Errorf("%s: log %q does not report the panic", name, logs)
		}
	}
}

func TestErrorHandlerNilFailsBuild(t *testing.T) {
	b := httpserver.New(rejecting(notFound())).ErrorHandler(nil).ErrorHandler(answering(0, 200, ""))
	if _, err := b.Build(context.Background()); err == nil {
		t.Fatal("Build: nil error, want the nil error handler")
	}
}

func TestBindingErrorHandlerNilFailsBuild(t *testing.T) {
	b := httpserver.New(rejecting(notFound())).Authenticator(func(b *httpserver.Binding) httpserver.Authenticator {
		b.ErrorHandler(nil)
		return allowAll{}
	})
	if _, err := b.Build(context.Background()); err == nil {
		t.Fatal("Build: nil error, want the nil error handler")
	}
}

type allowAll struct{}

func (allowAll) Authenticate(*http.Request) (securityctx.Principal, error) {
	return securityctx.User("alice"), nil
}
func (allowAll) Challenge() string { return "" }

func TestABindingHandlerIsInTheChainAfterTheServicesOnATie(t *testing.T) {
	factory := func(b *httpserver.Binding) httpserver.Authenticator {
		b.ErrorHandler(answering(httpserver.OrderAuthenticator, http.StatusSeeOther, "authenticator, early"))
		b.ErrorHandler(answering(0, http.StatusTeapot, "authenticator, tie"))
		return allowAll{}
	}

	rec := serveBuilt(t, httpserver.New(rejecting(notFound())).Authenticator(factory).
		ErrorHandler(answering(0, http.StatusGone, "service")))
	if got := rec.Body.String(); got != "authenticator, early" {
		t.Errorf("body = %q, want the authenticator's handler at OrderAuthenticator", got)
	}

	tie := func(b *httpserver.Binding) httpserver.Authenticator {
		b.ErrorHandler(answering(0, http.StatusTeapot, "authenticator, tie"))
		return allowAll{}
	}
	rec = serveBuilt(t, httpserver.New(rejecting(notFound())).
		ErrorHandler(answering(0, http.StatusGone, "service")).
		Authenticator(tie))
	if got := rec.Body.String(); got != "service" {
		t.Errorf("body = %q, want the service's handler on a tie", got)
	}

	declining := testHandler{handles: func(*http.Request, *httpserver.Rejection) bool { return false }}
	rec = serveBuilt(t, httpserver.New(rejecting(notFound())).ErrorHandler(declining).Authenticator(tie))
	if got := rec.Body.String(); got != "authenticator, tie" {
		t.Errorf("body = %q, want the authenticator's handler once the service's declines", got)
	}
}

func TestEachBuildHasItsOwnChain(t *testing.T) {
	b := httpserver.New(rejecting(notFound())).ErrorHandler(answering(0, http.StatusGone, "first"))
	first, err := b.Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	b.ErrorHandler(answering(-1, http.StatusTeapot, "second"))

	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Host = "127.0.0.1"
	rec := httptest.NewRecorder()
	first.Handler.ServeHTTP(rec, r)
	if got := rec.Body.String(); got != "first" {
		t.Errorf("first server answered %q, want %q", got, "first")
	}
	if got := serveBuilt(t, b).Body.String(); got != "second" {
		t.Errorf("second server answered %q, want %q", got, "second")
	}
}

func testLogger() (*logging.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return logging.Wrap(slog.NewTextHandler(&buf, nil), logging.HandlerOptions{}), &buf
}
