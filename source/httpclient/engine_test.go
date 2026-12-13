package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"
)

// newRequest returns a GET of target bound to ctx.
func newRequest(ctx context.Context, t *testing.T, target string) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}

	return req
}

// readAndClose reads and closes the body of resp.
func readAndClose(t *testing.T, resp *http.Response) string {
	t.Helper()

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return string(body)
}

// newServer starts an httptest server over handler, closed when the test ends.
func newServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	return server
}

// requestSnapshot is the part of a request a Transport must leave as it found it.
type requestSnapshot struct {
	Method string
	URL    string
	Host   string
	Header http.Header
}

func snapshot(req *http.Request) requestSnapshot {
	return requestSnapshot{
		Method: req.Method,
		URL:    req.URL.String(),
		Host:   req.Host,
		Header: req.Header.Clone(),
	}
}

func TestEngineReturnsTheResponse(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Method", r.Method)
		_, _ = io.WriteString(w, "hello")
	}))

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, server.URL))
	if err != nil {
		t.Fatal(err)
	}

	if body := readAndClose(t, resp); body != "hello" {
		t.Errorf("body = %q, want %q", body, "hello")
	}

	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Method") != http.MethodGet {
		t.Errorf("status = %d, X-Method = %q", resp.StatusCode, resp.Header.Get("X-Method"))
	}
}

func TestEngineEndsTheRequestWhenItsContextIsCancelled(t *testing.T) {
	t.Parallel()

	arrived := make(chan struct{})

	server := newServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}))

	ctx, cancel := context.WithCancel(t.Context())

	go func() {
		<-arrived
		cancel()
	}()

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(ctx, t, server.URL))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the cancellation")
	}

	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestEngineEndsTheBodyWhenItsContextIsCancelled(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(ctx, t, server.URL))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	cancel()

	if _, err := io.ReadAll(resp.Body); !errors.Is(err, context.Canceled) {
		t.Errorf("reading the body: err = %v, want context.Canceled", err)
	}
}

func TestEngineNegotiatesHTTP2OverTLS(t *testing.T) {
	t.Parallel()

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Proto)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())

	transport := defaultTransport()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}

	resp, err := newEngine(transport, RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, server.URL))
	if err != nil {
		t.Fatal(err)
	}

	body := readAndClose(t, resp)

	if resp.ProtoMajor != 2 || body != "HTTP/2.0" {
		t.Errorf("client protocol = %s, server protocol = %s, want HTTP/2.0 on both", resp.Proto, body)
	}
}

func TestEngineSpeaksHTTP1WithoutTLS(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Proto)
	}))

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, server.URL))
	if err != nil {
		t.Fatal(err)
	}

	if body := readAndClose(t, resp); body != "HTTP/1.1" {
		t.Errorf("server protocol = %s, want HTTP/1.1", body)
	}
}

func TestDefaultTransportHasTheSettingsOfDefaultTransport(t *testing.T) {
	t.Parallel()

	got := defaultTransport()
	want, ok := http.DefaultTransport.(*http.Transport)

	if !ok {
		t.Skip("http.DefaultTransport is not an *http.Transport")
	}

	if got == want {
		t.Fatal("defaultTransport returned http.DefaultTransport itself")
	}

	if !got.ForceAttemptHTTP2 ||
		got.MaxIdleConns != want.MaxIdleConns ||
		got.IdleConnTimeout != want.IdleConnTimeout ||
		got.TLSHandshakeTimeout != want.TLSHandshakeTimeout ||
		got.ExpectContinueTimeout != want.ExpectContinueTimeout ||
		got.Proxy == nil || got.DialContext == nil {
		t.Errorf("defaultTransport() = %+v, want the settings of %+v", got, want)
	}
}

func TestEngineDoesNotModifyTheRequest(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "1"})
	})

	server := newServer(t, mux)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	jar.SetCookies(serverURL, []*http.Cookie{{Name: "preset", Value: "1"}})

	engines := map[string]*Engine{
		"default":       NewEngine(RedirectPolicy{}),
		"client engine": NewClientEngine(&http.Client{Jar: jar}),
	}

	for name, engine := range engines {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := newRequest(t.Context(), t, server.URL+"/")
			req.Header.Set("X-Caller", "kept")

			before := snapshot(req)

			resp, err := engine.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			readAndClose(t, resp)

			if after := snapshot(req); !reflect.DeepEqual(before, after) {
				t.Errorf("request after RoundTrip = %+v, want %+v", after, before)
			}
		})
	}
}

func TestClientEngineAppliesTheClientTimeout(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	engine := NewClientEngine(&http.Client{Timeout: 50 * time.Millisecond})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, server.URL))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the timeout")
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) || !urlErr.Timeout() {
		t.Errorf("err = %v, want the client's timeout", err)
	}
}

func TestClientEngineAppliesTheClientCheckRedirect(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))

	engine := NewClientEngine(&http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, server.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}

	readAndClose(t, resp)

	if resp.StatusCode != http.StatusFound {
		t.Errorf("status = %d, want the unfollowed %d", resp.StatusCode, http.StatusFound)
	}
}

func TestClientEngineAppliesARedirectPolicy(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://other.invalid/", http.StatusFound)
	}))

	engine := NewClientEngine(&http.Client{CheckRedirect: RedirectPolicy{}.CheckRedirect})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, server.URL+"/"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the refusal")
	}

	var refused *RedirectHostError
	if !errors.As(err, &refused) {
		t.Errorf("err = %v, want a *RedirectHostError", err)
	}
}

func TestClientEngineAppliesTheClientJar(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/set", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc"})
	})
	mux.HandleFunc("/get", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("session")
		if err != nil {
			http.Error(w, "no session", http.StatusBadRequest)

			return
		}

		_, _ = io.WriteString(w, cookie.Value)
	})

	server := newServer(t, mux)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}

	engine := NewClientEngine(&http.Client{Jar: jar})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, server.URL+"/set"))
	if err != nil {
		t.Fatal(err)
	}

	readAndClose(t, resp)

	resp, err = engine.RoundTrip(newRequest(t.Context(), t, server.URL+"/get"))
	if err != nil {
		t.Fatal(err)
	}

	if body := readAndClose(t, resp); body != "abc" {
		t.Errorf("cookie sent = %q, want %q", body, "abc")
	}
}

func TestNewClientEnginePanicsOnANilClient(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Error("NewClientEngine(nil) did not panic")
		}
	}()

	NewClientEngine(nil)
}
