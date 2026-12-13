package httpclient

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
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

	// The expectation is the settings net/http documents for http.DefaultTransport, written out
	// rather than read from it, since any package can replace http.DefaultTransport.
	if got == http.DefaultTransport {
		t.Fatal("defaultTransport returned http.DefaultTransport itself")
	}

	if !got.ForceAttemptHTTP2 ||
		got.MaxIdleConns != 100 ||
		got.IdleConnTimeout != 90*time.Second ||
		got.TLSHandshakeTimeout != 10*time.Second ||
		got.ExpectContinueTimeout != 1*time.Second ||
		got.DialContext == nil {
		t.Errorf("defaultTransport() = %+v, want ForceAttemptHTTP2, MaxIdleConns 100, IdleConnTimeout 90s, "+
			"TLSHandshakeTimeout 10s, ExpectContinueTimeout 1s and a DialContext", got)
	}

	if got.Proxy == nil || reflect.ValueOf(got.Proxy).Pointer() != reflect.ValueOf(http.ProxyFromEnvironment).Pointer() {
		t.Error("defaultTransport().Proxy is not http.ProxyFromEnvironment")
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

// trailerBody is a request body whose reader sets the trailer X-Checksum on trailer as it reaches
// EOF, the way a body computes a value over what it has sent.
type trailerBody struct {
	data    io.Reader
	trailer http.Header
}

func (b *trailerBody) Read(p []byte) (int, error) {
	n, err := b.data.Read(p)
	if errors.Is(err, io.EOF) {
		b.trailer.Set("X-Checksum", "sum")
	}

	return n, err
}

func TestEngineSendsTrailerValuesTheBodySetsAtEOF(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)

			return
		}

		_, _ = io.WriteString(w, r.Trailer.Get("X-Checksum"))
	}))

	trailer := http.Header{"X-Checksum": nil}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL,
		&trailerBody{data: strings.NewReader("payload"), trailer: trailer})
	if err != nil {
		t.Fatal(err)
	}

	req.ContentLength = -1
	req.Trailer = trailer

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	if body := readAndClose(t, resp); body != "sum" {
		t.Errorf("trailer X-Checksum received = %q, want %q", body, "sum")
	}
}

func TestEngineErrorCarriesNoRedirectPassword(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://user:secret@other.invalid/", http.StatusFound)
	}))

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, server.URL+"/"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the refusal")
	}

	if err == nil {
		t.Fatal("the redirect to another host was followed")
	}

	if strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %q, carries the password of the redirect", err)
	}

	var refused *RedirectHostError
	if !errors.As(err, &refused) {
		t.Errorf("err = %v, want a *RedirectHostError", err)
	}
}

func TestEngineTimeoutErrorCarriesNoRequestPassword(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	serverURL.User = url.UserPassword("user", "secret")

	engine := NewClientEngine(&http.Client{Timeout: 50 * time.Millisecond})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, serverURL.String()))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the timeout")
	}

	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("err = %v, want a timeout", err)
	}

	if strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %q, carries the password of the request", err)
	}
}

func TestRedactURLErrorDropsThePasswordOfTheURL(t *testing.T) {
	t.Parallel()

	cause := errors.New("cause")
	err := redactURLError(&url.Error{Op: "Get", URL: "http://user:secret@example.test/p?q=1#f", Err: cause})

	if strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %q, carries the password", err)
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) || urlErr.URL != "http://example.test/p" {
		t.Errorf("err = %v, want a *url.Error with the URL http://example.test/p", err)
	}

	if !errors.Is(err, cause) {
		t.Error("the cause was lost")
	}
}

func TestEngineErrorCarriesNoUnparsableLocation(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://user:secret@other.invalid/%zz")
		w.WriteHeader(http.StatusFound)
	}))

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, server.URL+"/"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	if err == nil {
		t.Fatal("the unparsable Location was followed")
	}

	if strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %q, carries the password of the Location", err)
	}
}

func TestEngineErrorCarriesNoRequestQuery(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	engine := NewClientEngine(&http.Client{Timeout: 50 * time.Millisecond})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, server.URL+"/obj?X-Amz-Signature=SECRETSIG#frag"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the timeout")
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		t.Fatalf("err = %v, want a *url.Error", err)
	}

	if want := server.URL + "/obj"; urlErr.URL != want {
		t.Errorf("URL = %q, want %q", urlErr.URL, want)
	}
}

func TestEngineHTTP2PathErrorCarriesNoRequestQuery(t *testing.T) {
	t.Parallel()

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())

	transport := defaultTransport()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}

	req := newRequest(t.Context(), t, server.URL)
	req.URL.Path = "invalid-target"
	req.URL.RawQuery = "X-Amz-Signature=SECRETSIG"

	resp, err := newEngine(transport, RedirectPolicy{}).RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	if err == nil {
		t.Fatal("the request with an invalid HTTP/2 :path was sent")
	}

	if strings.Contains(err.Error(), "SECRETSIG") {
		t.Errorf("err = %q, carries the query of the request", err)
	}

	if !strings.Contains(err.Error(), "not a valid HTTP/2 request target") {
		t.Errorf("err = %q, want it to name the invalid request target", err)
	}
}

func TestEngineErrorRedactsAURLWithAControlCharacter(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	req := newRequest(t.Context(), t, server.URL+"/obj")
	req.URL.RawQuery = "X-Amz-Signature=SECRETSIG\x01"

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		t.Fatalf("err = %v, want a *url.Error", err)
	}

	if urlErr.URL != "[unparsable URL redacted]" {
		t.Errorf("URL = %q, want the placeholder", urlErr.URL)
	}

	if strings.Contains(err.Error(), "SECRETSIG") {
		t.Errorf("err = %q, carries the query of the request", err)
	}
}

func TestEngineErrorRedactsAURLWhoseUsernameHoldsAPercentSign(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	serverURL, err := url.Parse(server.URL + "/obj?X-Amz-Signature=SECRETSIG")
	if err != nil {
		t.Fatal(err)
	}

	serverURL.User = url.UserPassword("us%er", "SECRETPASS")

	engine := NewClientEngine(&http.Client{Timeout: 50 * time.Millisecond})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, serverURL.String()))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the timeout")
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		t.Fatalf("err = %v, want a *url.Error", err)
	}

	for _, secret := range []string{"SECRETSIG", "SECRETPASS", "us%er"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("err = %q, carries %s", err, secret)
		}
	}
}

func TestEngineErrorRedactsAURLWhoseUsernameHoldsASlash(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	serverURL, err := url.Parse(server.URL + "/obj?X-Amz-Signature=SECRETSIG")
	if err != nil {
		t.Fatal(err)
	}

	serverURL.User = url.UserPassword("evil.example/SECRETUSER", "SECRETPASS")

	engine := NewClientEngine(&http.Client{Timeout: 50 * time.Millisecond})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, serverURL.String()))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the timeout")
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		t.Fatalf("err = %v, want a *url.Error", err)
	}

	if urlErr.URL != "[unparsable URL redacted]" {
		t.Errorf("URL = %q, want the placeholder", urlErr.URL)
	}

	for _, secret := range []string{"SECRETSIG", "SECRETPASS", "SECRETUSER"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("err = %q, carries %s", err, secret)
		}
	}
}

func TestEngineErrorCarriesNoMalformedResponseHeaderLine(t *testing.T) {
	t.Parallel()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		_, _ = http.ReadRequest(bufio.NewReader(conn))
		_, _ = io.WriteString(conn, "HTTP/1.1 302 Found\r\n"+
			"Location: /next?X-Amz-Signature=SECRETSIG\x01\r\n"+
			"Content-Length: 0\r\nConnection: close\r\n\r\n")
	}()

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, "http://"+listener.Addr().String()+"/"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	if err == nil {
		t.Fatal("the response with a malformed header was accepted")
	}

	if strings.Contains(err.Error(), "SECRETSIG") {
		t.Errorf("err = %q, carries the query of the Location header", err)
	}

	if !strings.Contains(err.Error(), "malformed header") {
		t.Errorf("err = %q, want it to name the malformed header", err)
	}
}

func TestEngineErrorCarriesNoMalformedHTTP2ResponseHeader(t *testing.T) {
	t.Parallel()

	const secret = "secret-h2-header-marker"

	for caseName, field := range map[string][2]string{
		"name":  {"bad header " + secret, "v"},
		"value": {"x-" + secret, "bad\x01value"},
	} {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewUnstartedServer(http.NotFoundHandler())
			server.EnableHTTP2 = true
			server.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
				"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
					serveH2Header(conn, field[0], field[1])
				},
			}
			server.StartTLS()
			t.Cleanup(server.Close)

			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())

			// The default Engine's transport, trusting the test server's certificate.
			transport := defaultTransport()
			transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			t.Cleanup(transport.CloseIdleConnections)

			resp, err := newEngine(transport, RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, server.URL+"/x"))
			if resp != nil {
				_ = resp.Body.Close()

				t.Error("a response came back with the failure")
			}

			if err == nil {
				t.Fatal("the response with a malformed header was accepted")
			}

			if strings.Contains(err.Error(), secret) {
				t.Errorf("err = %q, carries the header field", err)
			}

			if !strings.Contains(err.Error(), "malformed header") {
				t.Errorf("err = %q, want it to name the malformed header", err)
			}
		})
	}
}

func TestEngineErrorCarriesNoHTTP2GoAwayDebugData(t *testing.T) {
	t.Parallel()

	const secret = "secret-h2-goaway-marker"

	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.EnableHTTP2 = true
	server.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
		"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
			serveH2GoAway(conn, nil, secret)
		},
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())

	transport := defaultTransport()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	t.Cleanup(transport.CloseIdleConnections)

	resp, err := newEngine(transport, RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, server.URL+"/x"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	if err == nil {
		t.Fatal("the request ended by a GOAWAY succeeded")
	}

	if strings.Contains(err.Error(), secret) {
		t.Errorf("err = %q, carries the GOAWAY debug data", err)
	}

	if !strings.Contains(err.Error(), "GOAWAY") {
		t.Errorf("err = %q, want it to name the GOAWAY", err)
	}
}

func TestEngineErrorNamesAnInvalidRequestHeaderAsTheRequest(t *testing.T) {
	t.Parallel()

	const secret = "secret-request-header-marker"

	server := newServer(t, http.NotFoundHandler())

	for name, header := range map[string][2]string{
		"name":  {"X-" + secret + " bad", "v"},
		"value": {"X-" + secret, "bad\x01value"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := newRequest(t.Context(), t, server.URL+"/")
			req.Header[header[0]] = []string{header[1]}

			resp, err := NewEngine(RedirectPolicy{}).RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()

				t.Error("a response came back with the failure")
			}

			if err == nil {
				t.Fatal("the request with an invalid header was sent")
			}

			if strings.Contains(err.Error(), secret) {
				t.Errorf("err = %q, carries the header name", err)
			}

			if !strings.Contains(err.Error(), "the request carried an invalid header field") {
				t.Errorf("err = %q, want it to name the request's invalid header field", err)
			}

			if strings.Contains(err.Error(), "response") {
				t.Errorf("err = %q, names the response", err)
			}
		})
	}
}

func TestEngineErrorCarriesNoConnectionSpecificRequestHeader(t *testing.T) {
	t.Parallel()

	const secret = "secret-connection-header-marker"

	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())

	for _, name := range []string{"Upgrade", "Transfer-Encoding", "Connection"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			transport := defaultTransport()
			transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			t.Cleanup(transport.CloseIdleConnections)

			req := newRequest(t.Context(), t, server.URL+"/")
			req.Header.Set(name, secret)

			resp, err := newEngine(transport, RedirectPolicy{}).RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()

				t.Error("a response came back with the failure")
			}

			if err == nil {
				t.Fatalf("the request with the %s header was sent over HTTP/2", name)
			}

			if strings.Contains(err.Error(), secret) {
				t.Errorf("err = %q, carries the header value", err)
			}

			if !strings.Contains(err.Error(), "connection-specific header") {
				t.Errorf("err = %q, want it to name the connection-specific header", err)
			}
		})
	}
}

func TestRedactURLErrorKeepsTheTimeoutOfAReplacedCause(t *testing.T) {
	t.Parallel()

	const secret = "secret-timeout-goaway-marker"

	cause := &timeoutCause{text: "http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug=" + secret}
	err := redactURLError(&url.Error{Op: "Get", URL: "https://example.test/", Err: cause})

	if strings.Contains(err.Error(), secret) {
		t.Errorf("err = %q, carries the GOAWAY debug data", err)
	}

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want it to match context.DeadlineExceeded", err)
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) || !urlErr.Timeout() {
		t.Errorf("err = %v, want a *url.Error reporting a timeout", err)
	}
}

func TestRedactURLErrorKeepsTheCancellationOfAReplacedCause(t *testing.T) {
	t.Parallel()

	cause := fmt.Errorf("http2: server sent GOAWAY and closed the connection; debug=secret: %w", context.Canceled)
	err := redactURLError(&url.Error{Op: "Get", URL: "https://example.test/", Err: cause})

	if strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %q, carries the GOAWAY debug data", err)
	}

	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want it to match context.Canceled", err)
	}

	var urlErr *url.Error
	if !errors.As(err, &urlErr) || urlErr.Timeout() {
		t.Errorf("err = %v, want a *url.Error reporting no timeout", err)
	}
}

// timeoutCause is an error as http.Client.Do reports a request its Timeout ends: its text is the
// underlying error's, it reports Timeout() true and it matches context.DeadlineExceeded.
type timeoutCause struct{ text string }

func (e *timeoutCause) Error() string        { return e.text }
func (e *timeoutCause) Timeout() bool        { return true }
func (e *timeoutCause) Is(target error) bool { return target == context.DeadlineExceeded }

func TestEngineErrorCarriesNoProxyReasonPhrase(t *testing.T) {
	t.Parallel()

	const secret = "SECRET-PROXY-REASON-MARKER"

	addr := serveRawResponse(t, "HTTP/1.1 407 Denied "+secret+"\r\nContent-Length: 0\r\n\r\n")

	transport := defaultTransport()
	transport.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: addr})
	t.Cleanup(transport.CloseIdleConnections)

	resp, err := newEngine(transport, RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, "https://origin.example/x"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	if err == nil {
		t.Fatal("the request through a proxy refusing CONNECT succeeded")
	}

	if strings.Contains(err.Error(), secret) {
		t.Errorf("err = %q, carries the proxy's reason phrase", err)
	}

	if !strings.Contains(err.Error(), "the proxy refused CONNECT with status 407") {
		t.Errorf("err = %q, want it to name the proxy's status", err)
	}
}

// closeRecorder is an http.RoundTripper that records a call to CloseIdleConnections.
type closeRecorder struct {
	closed atomic.Bool
}

func (*closeRecorder) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("closeRecorder sends no request")
}

func (c *closeRecorder) CloseIdleConnections() {
	c.closed.Store(true)
}

func TestEngineCloseIdleConnectionsReachesTheInnerTransport(t *testing.T) {
	t.Parallel()

	recorder := &closeRecorder{}
	engine := NewClientEngine(&http.Client{Transport: recorder})

	(&http.Client{Transport: engine}).CloseIdleConnections()

	if !recorder.closed.Load() {
		t.Error("CloseIdleConnections on a client over the Engine did not reach the Engine's transport")
	}
}

func TestClientEngineLeavesTheRedirectToTheOuterClient(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "target")
	})

	server := newServer(t, mux)

	engine := NewClientEngine(&http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})

	resp, err := engine.RoundTrip(newRequest(t.Context(), t, server.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}

	readAndClose(t, resp)

	if resp.StatusCode != http.StatusFound {
		t.Errorf("Engine status = %d, want the unfollowed %d", resp.StatusCode, http.StatusFound)
	}

	var checked atomic.Int32

	outer := &http.Client{
		Transport: engine,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			checked.Add(1)

			return nil
		},
	}

	resp, err = outer.Do(newRequest(t.Context(), t, server.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}

	if body := readAndClose(t, resp); body != "target" {
		t.Errorf("outer client body = %q, want %q", body, "target")
	}

	if n := checked.Load(); n != 1 {
		t.Errorf("outer CheckRedirect ran %d times, want 1", n)
	}
}

func TestClientEngineClosesTheReplayBodyOfARefusedRedirect(t *testing.T) {
	t.Parallel()

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)

		http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
	}))

	engine := NewClientEngine(&http.Client{
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			if req.Body != nil {
				_ = req.Body.Close()
			}

			return http.ErrUseLastResponse
		},
	})

	var (
		mu      sync.Mutex
		replays []*closeTracker
	)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}

	req.GetBody = func() (io.ReadCloser, error) {
		body := &closeTracker{Reader: strings.NewReader("payload")}

		mu.Lock()
		replays = append(replays, body)
		mu.Unlock()

		return body, nil
	}

	resp, err := engine.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	readAndClose(t, resp)

	mu.Lock()
	defer mu.Unlock()

	if len(replays) == 0 {
		t.Fatal("GetBody was never called")
	}

	for i, body := range replays {
		if !body.closed.Load() {
			t.Errorf("replay body %d was not closed", i)
		}
	}
}

// closeTracker is a request body that records Close.
type closeTracker struct {
	io.Reader
	closed atomic.Bool
}

func (c *closeTracker) Close() error {
	c.closed.Store(true)

	return nil
}

func TestDefaultDialerDurations(t *testing.T) {
	d := defaultDialer()
	if d.Timeout != 30*time.Second {
		t.Errorf("Timeout = %v, want 30s", d.Timeout)
	}
	if d.KeepAlive != 30*time.Second {
		t.Errorf("KeepAlive = %v, want 30s", d.KeepAlive)
	}
}

// serveRawResponse accepts one connection on a new listener, reads a request from it and writes
// response verbatim. It returns the listener's address.
func serveRawResponse(t *testing.T, response string) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		_, _ = http.ReadRequest(bufio.NewReader(conn))
		_, _ = io.WriteString(conn, response)
	}()

	return listener.Addr().String()
}

func TestEngineErrorCarriesNoUnparsableStatusLine(t *testing.T) {
	t.Parallel()

	addr := serveRawResponse(t, "Location: /next?X-Amz-Signature=SECRETSIG\r\n"+
		"Content-Length: 0\r\nConnection: close\r\n\r\n")

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, "http://"+addr+"/"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	if err == nil {
		t.Fatal("the response with an unparsable status line was accepted")
	}

	if strings.Contains(err.Error(), "SECRETSIG") {
		t.Errorf("err = %q, carries the query of the status line", err)
	}

	if !strings.Contains(err.Error(), "status line") {
		t.Errorf("err = %q, want it to name the status line", err)
	}
}

func TestEngineErrorCarriesNoUnparsableContentLength(t *testing.T) {
	t.Parallel()

	addr := serveRawResponse(t, "HTTP/1.1 200 OK\r\n"+
		"Content-Length: https://example.com/next?X-Amz-Signature=SECRETSIG\r\n"+
		"Connection: close\r\n\r\n")

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, "http://"+addr+"/"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	if err == nil {
		t.Fatal("the response with an unparsable Content-Length was accepted")
	}

	if strings.Contains(err.Error(), "SECRETSIG") {
		t.Errorf("err = %q, carries the query of the Content-Length", err)
	}

	if !strings.Contains(err.Error(), "framing headers") {
		t.Errorf("err = %q, want it to name the framing headers", err)
	}
}

func TestEngineErrorCarriesNoConflictingContentLength(t *testing.T) {
	t.Parallel()

	addr := serveRawResponse(t, "HTTP/1.1 200 OK\r\n"+
		"Content-Length: 5\r\nContent-Length: SECRET-CL-MARKER\r\n"+
		"Connection: close\r\n\r\n")

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, "http://"+addr+"/"))
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the failure")
	}

	if err == nil {
		t.Fatal("the response with conflicting Content-Length headers was accepted")
	}

	if strings.Contains(err.Error(), "SECRET-CL-MARKER") {
		t.Errorf("err = %q, carries a Content-Length value", err)
	}

	if !strings.Contains(err.Error(), "framing headers") {
		t.Errorf("err = %q, want it to name the framing headers", err)
	}
}

func TestEngineErrorCarriesNoUnparsableTransferEncoding(t *testing.T) {
	t.Parallel()

	for name, header := range map[string]string{
		"unsupported": "Transfer-Encoding: https://example.com/next?X-Amz-Signature=SECRETSIG\r\n",
		"repeated": "Transfer-Encoding: chunked\r\n" +
			"Transfer-Encoding: https://example.com/next?X-Amz-Signature=SECRETSIG\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			addr := serveRawResponse(t, "HTTP/1.1 200 OK\r\n"+header+"Connection: close\r\n\r\n")

			resp, err := NewEngine(RedirectPolicy{}).RoundTrip(newRequest(t.Context(), t, "http://"+addr+"/"))
			if resp != nil {
				_ = resp.Body.Close()

				t.Error("a response came back with the failure")
			}

			if err == nil {
				t.Fatal("the response with an unparsable Transfer-Encoding was accepted")
			}

			if strings.Contains(err.Error(), "SECRETSIG") {
				t.Errorf("err = %q, carries the query of the Transfer-Encoding", err)
			}

			if !strings.Contains(err.Error(), "framing headers") {
				t.Errorf("err = %q, want it to name the framing headers", err)
			}
		})
	}
}

func TestEngineRefusesAHostOtherThanTheURLAuthority(t *testing.T) {
	t.Parallel()

	var reached atomic.Bool

	server := newServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached.Store(true)
	}))

	for name, host := range map[string]string{
		"another host": "other.example",
		"another port": "127.0.0.1:1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := newRequest(t.Context(), t, server.URL+"/")
			req.Host = host
			req.Header.Set("Authorization", "Bearer secret-token")

			before := snapshot(req)

			resp, err := NewEngine(RedirectPolicy{}).RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()

				t.Error("a response came back with the refusal")
			}

			var refused *ConfigError
			if !errors.As(err, &refused) || refused.Field != "Host" {
				t.Fatalf("err = %v, want a *ConfigError for Host", err)
			}

			if after := snapshot(req); !reflect.DeepEqual(before, after) {
				t.Errorf("request after RoundTrip = %+v, want %+v", after, before)
			}
		})
	}

	t.Cleanup(func() {
		if reached.Load() {
			t.Error("the server received a request whose Host differs from its URL's authority")
		}
	})
}

func TestEngineSendsAHostEqualToTheURLAuthority(t *testing.T) {
	t.Parallel()

	var hosts sync.Map

	server := newServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		hosts.Store(r.URL.Path, r.Host)
	}))

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	for name, host := range map[string]string{
		"empty": "",
		"equal": serverURL.Host,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := newRequest(t.Context(), t, server.URL+"/"+name)
			req.Host = host

			resp, err := NewEngine(RedirectPolicy{}).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			readAndClose(t, resp)

			if got, _ := hosts.Load("/" + name); got != serverURL.Host {
				t.Errorf("server received Host %v, want %q", got, serverURL.Host)
			}
		})
	}
}

// hostRecorder is a RoundTripper that records the Host of each request it is given and answers 204.
type hostRecorder struct {
	hosts chan string
}

func (h hostRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	h.hosts <- req.Host

	return &http.Response{
		StatusCode: http.StatusNoContent,
		Body:       http.NoBody,
		Request:    req,
	}, nil
}

func TestEngineSendsAHostEqualToTheURLAuthorityModuloTheDefaultPortAsTheURLGivesIt(t *testing.T) {
	t.Parallel()

	for target, host := range map[string]string{
		"http://example.com/":      "example.com:80",
		"https://example.com/":     "example.com:443",
		"http://example.com:80/":   "example.com",
		"https://EXAMPLE.com:443/": "example.com",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			recorder := hostRecorder{hosts: make(chan string, 1)}

			req := newRequest(t.Context(), t, target)
			req.Host = host

			resp, err := NewClientEngine(&http.Client{Transport: recorder}).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			readAndClose(t, resp)

			if got := <-recorder.hosts; got != "" {
				t.Errorf("transport received Host %q, want it empty, so the URL gives the Host header", got)
			}
		})
	}
}

func TestEngineClosesTheBodyOfARefusedRequest(t *testing.T) {
	t.Parallel()

	for name, refuse := range map[string]func(req *http.Request){
		"Host":   func(req *http.Request) { req.Host = "other.example" },
		"opaque": func(req *http.Request) { req.URL.Opaque = "//other.example/x" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			body := &countingBody{}

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://example.com/", body)
			if err != nil {
				t.Fatal(err)
			}

			refuse(req)

			if _, err := NewEngine(RedirectPolicy{}).RoundTrip(req); err == nil {
				t.Fatal("RoundTrip accepted the request")
			}

			if got := body.closes.Load(); got != 1 {
				t.Errorf("body closed %d times, want 1", got)
			}
		})
	}
}

func TestEngineRefusesARequestWithoutABody(t *testing.T) {
	t.Parallel()

	req := newRequest(t.Context(), t, "http://example.com/")
	req.Host = "other.example"
	req.Body = nil

	var refused *ConfigError
	if _, err := NewEngine(RedirectPolicy{}).RoundTrip(req); !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a *ConfigError", err)
	}
}

func TestEngineRefusesAnOpaqueURL(t *testing.T) {
	t.Parallel()

	var reached atomic.Bool

	server := newServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached.Store(true)
	}))

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	req := newRequest(t.Context(), t, server.URL+"/")
	req.URL.Opaque = "//other.example/x"
	req.Host = serverURL.Host

	resp, err := NewEngine(RedirectPolicy{}).RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the refusal")
	}

	var refused *ConfigError
	if !errors.As(err, &refused) || refused.Field != "URL" {
		t.Fatalf("err = %v, want a *ConfigError for URL", err)
	}

	if reached.Load() {
		t.Error("the server received a request whose URL is opaque")
	}
}

// hopRecorder is a RoundTripper that answers a request to from with a redirect to location and
// records the Cookie header and the Host header of every other request it is given.
type hopRecorder struct {
	from     string
	location string
	cookies  chan string
	hosts    chan string
}

func (h hopRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == h.from {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {h.location}},
			Body:       http.NoBody,
			Request:    req,
		}, nil
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}

	h.cookies <- req.Header.Get("Cookie")
	h.hosts <- host

	return &http.Response{
		StatusCode: http.StatusNoContent,
		Body:       http.NoBody,
		Request:    req,
	}, nil
}

func TestEngineSendsNoJarCookieOfTheOriginalHostAcrossASchemeRelativeRedirect(t *testing.T) {
	t.Parallel()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}

	jar.SetCookies(&url.URL{Scheme: "https", Host: "a.example"}, []*http.Cookie{{Name: "session", Value: "secret"}})

	recorder := hopRecorder{
		from:     "a.example",
		location: "//b.example/x",
		cookies:  make(chan string, 1),
		hosts:    make(chan string, 1),
	}

	engine := NewClientEngine(&http.Client{
		Transport:     recorder,
		Jar:           jar,
		CheckRedirect: RedirectPolicy{AllowOtherHosts: true}.CheckRedirect,
	})

	req := newRequest(t.Context(), t, "https://a.example/")
	req.Host = "a.example:443"

	resp, err := engine.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	readAndClose(t, resp)

	if got := <-recorder.cookies; got != "" {
		t.Errorf("b.example received Cookie %q, want none", got)
	}

	if got := <-recorder.hosts; got != "b.example" {
		t.Errorf("b.example received Host %q, want %q", got, "b.example")
	}
}

func TestEngineSendsTheRedirectURLHostAcrossASchemeRelativeRedirect(t *testing.T) {
	t.Parallel()

	recorder := hopRecorder{
		from:     "example.com",
		location: "//example.com:8080/x",
		cookies:  make(chan string, 1),
		hosts:    make(chan string, 1),
	}

	engine := NewClientEngine(&http.Client{
		Transport:     recorder,
		CheckRedirect: RedirectPolicy{AllowOtherHosts: true}.CheckRedirect,
	})

	req := newRequest(t.Context(), t, "http://example.com/")
	req.Host = "example.com:80"

	resp, err := engine.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	readAndClose(t, resp)

	<-recorder.cookies

	if got := <-recorder.hosts; got != "example.com:8080" {
		t.Errorf("the redirect was sent with Host %q, want %q", got, "example.com:8080")
	}
}
