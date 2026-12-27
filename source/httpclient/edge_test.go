package httpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func nilBodyEngine() Transport {
	return TransportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: nil, Body: nil}, nil
	})
}

func TestBodyFuncReturningNilReadCloserSendsNoBody(t *testing.T) {
	t.Parallel()

	open, length, err := funcBody(func() (io.ReadCloser, error) { return nil, nil }, "text/plain").prepare()
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	if length != 0 {
		t.Errorf("length = %d, want 0", length)
	}

	rc, err := open()
	if err != nil || rc != http.NoBody {
		t.Fatalf("open = %v, %v, want http.NoBody", rc, err)
	}
}

func TestRedactSendErrorKeepsAnErrorWithoutACause(t *testing.T) {
	t.Parallel()

	want := errors.New("plain")
	if got := redactSendError(t.Context(), want); got != want {
		t.Errorf("redactSendError = %v, want the error itself", got)
	}

	noCause := &url.Error{Op: "Get", URL: "https://example.test/"}
	if got := redactSendError(t.Context(), noCause); got != noCause || noCause.Err != nil {
		t.Errorf("redactSendError left the cause %v, want the error itself with none", noCause.Err)
	}
}

func TestRefuseProxyConnectNamesOnlyTheStatus(t *testing.T) {
	t.Parallel()

	if err := refuseProxyConnect(context.Background(), nil, nil, &http.Response{StatusCode: http.StatusOK}); err != nil {
		t.Errorf("status 200: error = %v, want nil", err)
	}

	err := refuseProxyConnect(context.Background(), nil, nil, &http.Response{StatusCode: http.StatusForbidden, Status: "403 secret reason"})
	if err == nil || !strings.Contains(err.Error(), "the proxy refused CONNECT with status 403") || strings.Contains(err.Error(), "secret") {
		t.Errorf("status 403: error = %v, want one naming only the status", err)
	}
}

func TestRedirectPolicyAllowsACheckWithoutHistory(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := (RedirectPolicy{}).CheckRedirect(req, nil); err != nil {
		t.Errorf("CheckRedirect with no via = %v, want nil", err)
	}
}

func TestEffectivePortIsEmptyForAnotherScheme(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]string{
		"ftp://example.test/":       "",
		"http://example.test/":      "80",
		"HTTPS://example.test/":     "443",
		"ftp://example.test:21/":    "21",
		"http://example.test:0080/": "0080",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}

		if got := effectivePort(u); got != want {
			t.Errorf("effectivePort(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestTerminalsRefuseANilContext(t *testing.T) {
	t.Parallel()

	c, err := New(WithBaseURL("https://api.example.com"), WithEngine(okEngine()))
	if err != nil {
		t.Fatal(err)
	}

	//nolint:staticcheck // a nil Context is the case under test.
	err = c.Get("/x").Do(nil)
	if err == nil || !strings.Contains(err.Error(), "nil Context") {
		t.Errorf("Do(nil) error = %v, want one naming the nil Context", err)
	}
}

func TestResolveURLRefusesARelativeURLWithoutABase(t *testing.T) {
	t.Parallel()

	_, err := resolveURL(nil, "/x", "")

	var ce *ConfigError
	if !errors.As(err, &ce) || ce.Field != "URL" || !strings.Contains(ce.Reason, "no base URL") {
		t.Errorf("resolveURL error = %v, want *ConfigError for URL naming the missing base", err)
	}
}

func TestTerminalsReplaceANilResponseBody(t *testing.T) {
	t.Parallel()

	c, err := New(WithBaseURL("https://api.example.com"), WithEngine(nilBodyEngine()))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := c.Get("/x").Response(context.Background())
	if err != nil {
		t.Fatalf("Response: %v", err)
	}

	if data, err := io.ReadAll(resp.Body); err != nil || len(data) != 0 {
		t.Errorf("Response body = %q, %v, want empty", data, err)
	}

	if err := c.Get("/x").Do(context.Background()); err != nil {
		t.Errorf("Do: %v", err)
	}
}

func TestStatusErrorCarriesAnEmptyHeaderForAResponseWithoutOne(t *testing.T) {
	t.Parallel()

	engine := TransportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusTeapot, Body: nil}, nil
	})

	c, err := New(WithBaseURL("https://api.example.com"), WithEngine(engine))
	if err != nil {
		t.Fatal(err)
	}

	err = c.Get("/x").Do(context.Background())

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("Do error = %v, want *StatusError", err)
	}

	if se.Response == nil || se.Response.Header == nil {
		t.Fatalf("StatusError response = %+v, want a non-nil Header", se.Response)
	}
}

func TestNilValueIsAStoredNil(t *testing.T) {
	t.Parallel()

	var v storedNil = nilValue[int]{}
	v.storedNil()
}
