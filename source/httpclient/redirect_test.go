package httpclient_test

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/httpclient"
)

// get sends a GET of target through transport.
func get(t *testing.T, transport httpclient.Transport, target string) (*http.Response, error) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}

	return transport.RoundTrip(req)
}

// readBody reads and closes the body of resp.
func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return string(body)
}

// newRedirectingServer serves "/" with a redirect to location and "/target" with the body
// "target".
func newRedirectingServer(t *testing.T, location func(*http.Request) string) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, location(r), http.StatusFound)
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "target")
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server
}

// otherHostURL returns the URL of server with the host localhost, a host other than the
// 127.0.0.1 an httptest server's URL names.
func otherHostURL(t *testing.T, server *httptest.Server, path string) string {
	t.Helper()

	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	u.Host = "localhost:" + u.Port()
	u.Path = path

	return u.String()
}

func TestEngineFollowsARedirectToTheSameHost(t *testing.T) {
	t.Parallel()

	server := newRedirectingServer(t, func(*http.Request) string { return "/target" })

	resp, err := get(t, httpclient.NewEngine(httpclient.RedirectPolicy{}), server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}

	if body := readBody(t, resp); body != "target" {
		t.Errorf("body = %q, want %q", body, "target")
	}

	if resp.Request.URL.Path != "/target" {
		t.Errorf("final request path = %q, want /target", resp.Request.URL.Path)
	}
}

func TestEngineRefusesARedirectToAnotherHost(t *testing.T) {
	t.Parallel()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "other host")
	}))
	t.Cleanup(target.Close)

	location := otherHostURL(t, target, "/")
	server := newRedirectingServer(t, func(*http.Request) string { return location })

	resp, err := get(t, httpclient.NewEngine(httpclient.RedirectPolicy{}), server.URL+"/")
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the refusal")
	}

	var refused *httpclient.RedirectHostError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a *RedirectHostError", err)
	}

	if refused.From != "127.0.0.1" || refused.To != "localhost" || refused.Location != location {
		t.Errorf("refusal = %+v, want from 127.0.0.1 to localhost at %s", refused, location)
	}
}

func TestEngineFollowsARedirectToAnotherHostWhenAllowed(t *testing.T) {
	t.Parallel()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "other host")
	}))
	t.Cleanup(target.Close)

	location := otherHostURL(t, target, "/")
	server := newRedirectingServer(t, func(*http.Request) string { return location })

	engine := httpclient.NewEngine(httpclient.RedirectPolicy{AllowOtherHosts: true})

	resp, err := get(t, engine, server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}

	if body := readBody(t, resp); body != "other host" {
		t.Errorf("body = %q, want %q", body, "other host")
	}
}

func TestEngineStopsAfterMaxRedirects(t *testing.T) {
	t.Parallel()

	var (
		server  *httptest.Server
		handled atomic.Int64
	)

	server = newRedirectingServer(t, func(*http.Request) string {
		handled.Add(1)

		return server.URL + "/"
	})

	resp, err := get(t, httpclient.NewEngine(httpclient.RedirectPolicy{MaxRedirects: 3}), server.URL+"/")
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the error")
	}

	if err == nil || !strings.Contains(err.Error(), "stopped after 3 redirects") {
		t.Errorf("err = %v, want the redirect limit of 3", err)
	}

	// The original request and the 3 redirects followed reach the server; the fourth redirect is
	// refused before it is sent.
	if got := handled.Load(); got != 4 {
		t.Errorf("server handled %d requests, want 4", got)
	}
}

func TestEngineFollowsExactlyMaxRedirects(t *testing.T) {
	t.Parallel()

	var handled atomic.Int64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled.Add(1)

		switch r.URL.Path {
		case "/0":
			http.Redirect(w, r, "/1", http.StatusFound)
		case "/1":
			http.Redirect(w, r, "/2", http.StatusFound)
		case "/2":
			http.Redirect(w, r, "/3", http.StatusFound)
		default:
			_, _ = io.WriteString(w, "end of chain")
		}
	}))
	t.Cleanup(server.Close)

	resp, err := get(t, httpclient.NewEngine(httpclient.RedirectPolicy{MaxRedirects: 3}), server.URL+"/0")
	if err != nil {
		t.Fatal(err)
	}

	if body := readBody(t, resp); body != "end of chain" {
		t.Errorf("body = %q, want %q", body, "end of chain")
	}

	if got := handled.Load(); got != 4 {
		t.Errorf("server handled %d requests, want 4", got)
	}
}

func TestRedirectPolicyCheckRedirect(t *testing.T) {
	t.Parallel()

	request := func(target string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}

		return req
	}

	// hops returns via for a request that has followed n-1 redirects: the original request and
	// each redirect after it.
	hops := func(n int) []*http.Request {
		via := make([]*http.Request, n)
		for i := range via {
			via[i] = request("http://example.com/")
		}

		return via
	}

	tests := []struct {
		name        string
		policy      httpclient.RedirectPolicy
		req         *http.Request
		via         []*http.Request
		wantRefusal bool
		wantScheme  bool
		wantErr     bool
	}{
		{
			name: "same host",
			req:  request("http://example.com/next"),
			via:  []*http.Request{request("http://example.com/")},
		},
		{
			name: "same host in another case, scheme and port",
			req:  request("https://EXAMPLE.com:8443/next"),
			via:  []*http.Request{request("http://example.com/")},
		},
		{
			name:        "another host",
			req:         request("http://example.org/"),
			via:         []*http.Request{request("http://example.com/")},
			wantRefusal: true,
			wantErr:     true,
		},
		{
			name:        "another host compared with the original request",
			req:         request("http://example.org/"),
			via:         []*http.Request{request("http://example.com/"), request("http://example.org/")},
			wantRefusal: true,
			wantErr:     true,
		},
		{
			name:   "another host allowed",
			policy: httpclient.RedirectPolicy{AllowOtherHosts: true},
			req:    request("http://example.org/"),
			via:    []*http.Request{request("http://example.com/")},
		},
		{
			name:       "https to http on the same host",
			req:        request("http://example.com/next"),
			via:        []*http.Request{request("https://example.com/")},
			wantScheme: true,
			wantErr:    true,
		},
		{
			name:       "https to http after an https hop",
			req:        request("http://example.com/next"),
			via:        []*http.Request{request("HTTPS://example.com/"), request("https://example.com/a")},
			wantScheme: true,
			wantErr:    true,
		},
		{
			name:       "http to https to http on the same host",
			req:        request("http://example.com/b"),
			via:        []*http.Request{request("http://example.com/"), request("https://example.com/a")},
			wantScheme: true,
			wantErr:    true,
		},
		{
			name:   "http to https to http with the downgrade allowed",
			policy: httpclient.RedirectPolicy{AllowInsecureDowngrade: true},
			req:    request("http://example.com/b"),
			via:    []*http.Request{request("http://example.com/"), request("https://example.com/a")},
		},
		{
			name: "http after a downgraded hop",
			req:  request("http://example.com/b"),
			via:  []*http.Request{request("https://example.com/"), request("http://example.com/a")},
		},
		{
			name: "ASCII hosts in another case",
			req:  request("http://Example.COM/next"),
			via:  []*http.Request{request("http://eXAMPLE.com/")},
		},
		{
			name:        "sigma and final sigma are other hosts",
			req:         request("http://x\u03c2.example/"),
			via:         []*http.Request{request("http://x\u03c3.example/")},
			wantRefusal: true,
			wantErr:     true,
		},
		{
			name:        "hosts holding the byte 0x80 in another case are other hosts",
			req:         request("http://\x80A.example/"),
			via:         []*http.Request{request("http://\x80a.example/")},
			wantRefusal: true,
			wantErr:     true,
		},
		{
			name:        "Kelvin sign and k are other hosts",
			req:         request("http://\u212aey.example/"),
			via:         []*http.Request{request("http://key.example/")},
			wantRefusal: true,
			wantErr:     true,
		},
		{
			name:        "IPv6 zones that differ in case are other hosts",
			req:         request("http://[fe80::1%25ETH0]/next"),
			via:         []*http.Request{request("http://[fe80::1%25eth0]/")},
			wantRefusal: true,
			wantErr:     true,
		},
		{
			name: "IPv6 addresses in another case with an equal zone",
			req:  request("http://[FE80::1%25eth0]/next"),
			via:  []*http.Request{request("http://[fe80::1%25eth0]/")},
		},
		{
			name:        "an IPv6 address with a zone and one without are other hosts",
			req:         request("http://[fe80::1]/next"),
			via:         []*http.Request{request("http://[fe80::1%25eth0]/")},
			wantRefusal: true,
			wantErr:     true,
		},
		{
			name:       "https to http with other hosts allowed",
			policy:     httpclient.RedirectPolicy{AllowOtherHosts: true},
			req:        request("http://example.org/"),
			via:        []*http.Request{request("https://example.com/")},
			wantScheme: true,
			wantErr:    true,
		},
		{
			name:   "https to http with the downgrade allowed",
			policy: httpclient.RedirectPolicy{AllowInsecureDowngrade: true},
			req:    request("http://example.com/next"),
			via:    []*http.Request{request("https://example.com/")},
		},
		{
			name:        "https to http on another host with the downgrade allowed",
			policy:      httpclient.RedirectPolicy{AllowInsecureDowngrade: true},
			req:         request("http://example.org/"),
			via:         []*http.Request{request("https://example.com/")},
			wantRefusal: true,
			wantErr:     true,
		},
		{
			name: "https to https on the same host",
			req:  request("https://example.com/next"),
			via:  []*http.Request{request("https://example.com/")},
		},
		{
			name: "tenth redirect under the default limit",
			req:  request("http://example.com/"),
			via:  hops(10),
		},
		{
			name:    "eleventh redirect under the default limit",
			req:     request("http://example.com/"),
			via:     hops(11),
			wantErr: true,
		},
		{
			name:   "eleventh redirect under a limit of 11",
			policy: httpclient.RedirectPolicy{MaxRedirects: 11},
			req:    request("http://example.com/"),
			via:    hops(11),
		},
		{
			name:   "first redirect under a limit of 1",
			policy: httpclient.RedirectPolicy{MaxRedirects: 1},
			req:    request("http://example.com/"),
			via:    hops(1),
		},
		{
			name:    "second redirect under a limit of 1",
			policy:  httpclient.RedirectPolicy{MaxRedirects: 1},
			req:     request("http://example.com/"),
			via:     hops(2),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.policy.CheckRedirect(tt.req, tt.via)

			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %t", err, tt.wantErr)
			}

			var refused *httpclient.RedirectHostError
			if errors.As(err, &refused) != tt.wantRefusal {
				t.Errorf("err = %v, want a *RedirectHostError %t", err, tt.wantRefusal)
			}

			var downgraded *httpclient.RedirectSchemeError
			if errors.As(err, &downgraded) != tt.wantScheme {
				t.Errorf("err = %v, want a *RedirectSchemeError %t", err, tt.wantScheme)
			}
		})
	}
}

func TestRedirectSchemeErrorNamesTheSchemeOfThePreviousHop(t *testing.T) {
	t.Parallel()

	request := func(target string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}

		return req
	}

	via := []*http.Request{request("http://example.com/"), request("https://example.com/a")}

	err := httpclient.RedirectPolicy{}.CheckRedirect(request("http://example.com/b"), via)

	var refused *httpclient.RedirectSchemeError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a *RedirectSchemeError", err)
	}

	if refused.From != "https" || refused.To != "http" {
		t.Errorf("refusal = %+v, want from https to http", refused)
	}
}

func TestRedirectPolicyStripsCredentialsAcrossAnAuthority(t *testing.T) {
	t.Parallel()

	request := func(target string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("Authorization", "Bearer secret-token")
		req.Header.Set("Proxy-Authorization", "Basic cHJveHk6c2VjcmV0")
		req.Header.Set("Www-Authenticate", "Basic")
		req.Header.Set("Proxy-Authenticate", "Basic")
		req.Header.Set("Cookie", "session=secret")
		req.Header.Set("Cookie2", "legacy=secret")
		req.Header.Set("Referer", "https://example.com/")
		req.Header.Set("X-Amz-Security-Token", "session-token")
		req.Header.Set("X-Api-Key", "forwarded")

		return req
	}

	credentials := []string{
		"Authorization", "Proxy-Authorization", "Www-Authenticate", "Proxy-Authenticate",
		"Cookie", "Cookie2", "Referer", "X-Amz-Security-Token",
	}

	tests := []struct {
		name      string
		policy    httpclient.RedirectPolicy
		original  string
		target    string
		wantStrip bool
	}{
		{
			name:      "parent domain to subdomain",
			policy:    httpclient.RedirectPolicy{AllowOtherHosts: true},
			original:  "https://example.com/",
			target:    "https://api.example.com/next",
			wantStrip: true,
		},
		{
			name:      "same hostname on another port",
			original:  "http://example.com/",
			target:    "http://example.com:8080/next",
			wantStrip: true,
		},
		{
			name:      "http to https on the default ports",
			original:  "http://example.com/",
			target:    "https://example.com/next",
			wantStrip: true,
		},
		{
			name:      "https to http on the same host and port with the downgrade allowed",
			policy:    httpclient.RedirectPolicy{AllowInsecureDowngrade: true},
			original:  "https://example.com:8443/",
			target:    "http://example.com:8443/next",
			wantStrip: true,
		},
		{
			name:     "identical authority",
			original: "https://example.com/",
			target:   "https://example.com/next",
		},
		{
			name:     "identical authority with the default port and another case",
			original: "https://example.com/",
			target:   "HTTPS://EXAMPLE.com:443/next",
		},
		{
			name:      "the default port written with a leading zero",
			original:  "https://example.com/",
			target:    "https://example.com:0443/next",
			wantStrip: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req := request(tt.target)

			if err := tt.policy.CheckRedirect(req, []*http.Request{request(tt.original)}); err != nil {
				t.Fatalf("err = %v, want the redirect followed", err)
			}

			for _, name := range credentials {
				if got := req.Header.Get(name); (got == "") != tt.wantStrip {
					t.Errorf("%s = %q, want stripped %t", name, got, tt.wantStrip)
				}
			}

			if got := req.Header.Get("X-Api-Key"); got != "forwarded" {
				t.Errorf("X-Api-Key = %q, want it forwarded", got)
			}
		})
	}
}

func TestRedirectPolicyKeepsCredentialsOnARefusedRedirect(t *testing.T) {
	t.Parallel()

	original, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.org/", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer secret-token")

	if err := (httpclient.RedirectPolicy{}).CheckRedirect(req, []*http.Request{original}); err == nil {
		t.Fatal("the redirect to another host was allowed")
	}

	if got := req.Header.Get("Authorization"); got == "" {
		t.Error("a refused redirect had its headers changed")
	}
}

func TestEngineDropsAuthorizationOnARedirectToAnotherPort(t *testing.T) {
	t.Parallel()

	var (
		reached       atomic.Bool
		authorization atomic.Value
	)

	authorization.Store("")

	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		authorization.Store(r.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/landing", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL+"/start", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer secret-token")

	resp, err := httpclient.NewEngine(httpclient.RedirectPolicy{}).RoundTrip(req)
	if err != nil {
		t.Fatalf("err = %v, want the redirect to the same hostname followed", err)
	}

	_ = readBody(t, resp)

	if !reached.Load() {
		t.Fatal("the redirect did not reach the server on the other port")
	}

	if got, _ := authorization.Load().(string); got != "" {
		t.Errorf("server on the other port received Authorization %q", got)
	}
}

func TestRedirectRefusalRedactsTheLocationPassword(t *testing.T) {
	t.Parallel()

	request := func(target string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}

		return req
	}

	tests := map[string]struct {
		req *http.Request
		via *http.Request
	}{
		"another host": {
			req: request("https://svc:hunter2@other.example/p"),
			via: request("https://example.com/"),
		},
		"https to http": {
			req: request("http://svc:hunter2@example.com/p"),
			via: request("https://example.com/"),
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := httpclient.RedirectPolicy{}.CheckRedirect(tt.req, []*http.Request{tt.via})
			if err == nil {
				t.Fatal("the redirect was allowed")
			}

			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("Error() = %q, want the password redacted", err.Error())
			}

			if strings.Contains(err.Error(), "svc") {
				t.Errorf("Error() = %q, want the userinfo left out", err.Error())
			}

			if !strings.Contains(err.Error(), "example") || !strings.Contains(err.Error(), "/p") {
				t.Errorf("Error() = %q, want the host and path kept", err.Error())
			}
		})
	}
}

func TestEngineRefusesARedirectFromHTTPSToHTTPOnTheSameHost(t *testing.T) {
	t.Parallel()

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "cleartext")
	}))
	t.Cleanup(plain.Close)

	location := plain.URL + "/"

	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, location, http.StatusFound)
	}))
	t.Cleanup(secure.Close)

	newEngine := func(policy httpclient.RedirectPolicy) *httpclient.Engine {
		return httpclient.NewClientEngine(&http.Client{
			Transport:     secure.Client().Transport,
			CheckRedirect: policy.CheckRedirect,
		})
	}

	t.Run("refused by default", func(t *testing.T) {
		t.Parallel()

		resp, err := get(t, newEngine(httpclient.RedirectPolicy{}), secure.URL+"/")
		if resp != nil {
			_ = resp.Body.Close()

			t.Error("a response came back with the refusal")
		}

		var refused *httpclient.RedirectSchemeError
		if !errors.As(err, &refused) {
			t.Fatalf("err = %v, want a *RedirectSchemeError", err)
		}

		if refused.From != "https" || refused.To != "http" || refused.Location != location {
			t.Errorf("refusal = %+v, want from https to http at %s", refused, location)
		}
	})

	t.Run("followed when allowed", func(t *testing.T) {
		t.Parallel()

		resp, err := get(t, newEngine(httpclient.RedirectPolicy{AllowInsecureDowngrade: true}), secure.URL+"/")
		if err != nil {
			t.Fatal(err)
		}

		if body := readBody(t, resp); body != "cleartext" {
			t.Errorf("body = %q, want %q", body, "cleartext")
		}
	})
}

func TestRedirectSchemeErrorNamesBothSchemes(t *testing.T) {
	t.Parallel()

	err := &httpclient.RedirectSchemeError{From: "https", To: "http", Location: "http://example.com/"}

	for _, want := range []string{`"https"`, `"http"`, "http://example.com/"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Error() = %q, want it to contain %s", err.Error(), want)
		}
	}
}

func TestRedirectHostErrorNamesBothHosts(t *testing.T) {
	t.Parallel()

	err := &httpclient.RedirectHostError{From: "example.com", To: "example.org", Location: "http://example.org/"}

	for _, want := range []string{`"example.com"`, `"example.org"`, "http://example.org/"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Error() = %q, want it to contain %s", err.Error(), want)
		}
	}
}

// newPost returns a POST of body to target, whose GetBody http.NewRequestWithContext sets.
func newPost(t *testing.T, target, body string) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	if req.GetBody == nil {
		t.Fatal("GetBody = nil, want it set by http.NewRequestWithContext")
	}

	return req
}

func TestRedirectPolicyStripsCredentialsUnderAnySpelling(t *testing.T) {
	t.Parallel()

	original, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com:8080/next", nil)
	if err != nil {
		t.Fatal(err)
	}

	stored := []string{"authorization", "PROXY-AUTHORIZATION", "cookie", "Authorization"}
	for _, key := range stored {
		req.Header[key] = []string{"secret"}
	}

	req.Header.Set("X-Api-Key", "forwarded")

	if err := (httpclient.RedirectPolicy{}).CheckRedirect(req, []*http.Request{original}); err != nil {
		t.Fatalf("err = %v, want the redirect followed", err)
	}

	for _, key := range stored {
		if got, ok := req.Header[key]; ok {
			t.Errorf("header key %q = %q, want it deleted", key, got)
		}
	}

	if got := req.Header.Get("X-Api-Key"); got != "forwarded" {
		t.Errorf("X-Api-Key = %q, want it forwarded", got)
	}
}

func TestEngineDropsALowercaseAuthorizationOnARedirectToAnotherPort(t *testing.T) {
	t.Parallel()

	var (
		reached       atomic.Bool
		authorization atomic.Value
	)

	authorization.Store("")

	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		authorization.Store(r.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/landing", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL+"/start", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header["authorization"] = []string{"Bearer secret-token"}

	resp, err := httpclient.NewEngine(httpclient.RedirectPolicy{}).RoundTrip(req)
	if err != nil {
		t.Fatalf("err = %v, want the redirect to the same hostname followed", err)
	}

	_ = readBody(t, resp)

	if !reached.Load() {
		t.Fatal("the redirect did not reach the server on the other port")
	}

	if got, _ := authorization.Load().(string); got != "" {
		t.Errorf("server on the other port received Authorization %q", got)
	}
}

func TestRedirectPolicyComparesTheHostOverride(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		redirect  string
		hopHost   string
		wantStrip bool
	}{
		{
			name:      "absolute redirect to the gateway URL",
			redirect:  "https://gateway.example/next",
			wantStrip: true,
		},
		{
			name:     "relative redirect keeping the tenant",
			redirect: "https://gateway.example/next",
			hopHost:  "tenant.example",
		},
		{
			name:      "absolute redirect to the tenant's URL",
			redirect:  "https://TENANT.example:443/next",
			wantStrip: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			original, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://gateway.example/", nil)
			if err != nil {
				t.Fatal(err)
			}

			original.Host = "tenant.example"

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tt.redirect, nil)
			if err != nil {
				t.Fatal(err)
			}

			req.Host = tt.hopHost
			req.Header.Set("Authorization", "Bearer secret-token")

			policy := httpclient.RedirectPolicy{AllowOtherHosts: true}
			if err := policy.CheckRedirect(req, []*http.Request{original}); err != nil {
				t.Fatalf("err = %v, want the redirect followed", err)
			}

			if got := req.Header.Get("Authorization"); (got == "") != tt.wantStrip {
				t.Errorf("Authorization = %q, want stripped %t", got, tt.wantStrip)
			}
		})
	}
}

func TestEngineRefusesARedirectThatReplaysABodyDeclaredWithTrailers(t *testing.T) {
	t.Parallel()

	var replayed atomic.Bool

	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, "/echo", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/echo", func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		replayed.Store(true)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	req := newPost(t, server.URL+"/start", "payload")
	req.ContentLength = -1
	req.Trailer = http.Header{"X-Checksum": []string{"sum"}}

	resp, err := httpclient.NewEngine(httpclient.RedirectPolicy{}).RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the refusal")
	}

	var refused *httpclient.RedirectBodyError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a *RedirectBodyError", err)
	}

	if !strings.HasSuffix(refused.Location, "/echo") {
		t.Errorf("refusal = %+v, want the echo URL", refused)
	}

	if replayed.Load() {
		t.Error("the body declared with trailers was replayed")
	}
}

func TestRedirectPolicyRefusesATrailerBodyReplayWithOtherHostsAllowed(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"same authority":    "https://example.com/next",
		"another authority": "https://other.example/next",
	}

	for name, target := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			original := newPost(t, "https://example.com/", "payload")
			original.Trailer = http.Header{"X-Signature": nil}

			req := newPost(t, target, "payload")

			err := httpclient.RedirectPolicy{AllowOtherHosts: true}.CheckRedirect(req, []*http.Request{original})

			var refused *httpclient.RedirectBodyError
			if !errors.As(err, &refused) {
				t.Fatalf("err = %v, want a *RedirectBodyError", err)
			}

			if req.Trailer != nil {
				t.Errorf("Trailer = %v, want none set on the refused redirect", req.Trailer)
			}
		})
	}
}

func TestRedirectPolicyFollowsABodilessRedirectOfARequestDeclaredWithTrailers(t *testing.T) {
	t.Parallel()

	original := newPost(t, "https://example.com/", "payload")
	original.Trailer = http.Header{"X-Signature": nil}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/next", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := (httpclient.RedirectPolicy{}).CheckRedirect(req, []*http.Request{original}); err != nil {
		t.Fatalf("err = %v, want the redirect without a body followed", err)
	}

	if req.Trailer != nil {
		t.Errorf("Trailer = %v, want none", req.Trailer)
	}
}

// stallingBody yields one byte, then blocks until release is closed, then sets X-Sum on trailer
// and reports EOF. Close does not unblock it, so net/http is still sending it when an early
// response arrives.
type stallingBody struct {
	trailer http.Header
	release <-chan struct{}
	sent    bool
}

func (b *stallingBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		p[0] = 'a'

		return 1, nil
	}

	select {
	case <-b.release:
	case <-time.After(5 * time.Second):
	}

	b.trailer["X-Sum"] = []string{"first-hop"}

	return 0, io.EOF
}

func (*stallingBody) Close() error { return nil }

// trailerSettingBody yields "a", then at EOF sets X-Sum on trailer.
type trailerSettingBody struct {
	trailer http.Header
	sent    bool
}

func (b *trailerSettingBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		p[0] = 'a'

		return 1, nil
	}

	b.trailer["X-Sum"] = []string{"replay"}

	return 0, io.EOF
}

func (*trailerSettingBody) Close() error { return nil }

func TestEngineRefusesAnEarlyRedirectWhileTheFirstHopStillSendsItsTrailers(t *testing.T) {
	t.Parallel()

	var replayed atomic.Bool

	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)

			return
		}
		defer func() { _ = conn.Close() }()

		_, _ = buf.WriteString("HTTP/1.1 307 Temporary Redirect\r\nLocation: /echo\r\n" +
			"Content-Length: 0\r\nConnection: close\r\n\r\n")
		_ = buf.Flush()
		// The connection stays open briefly, so the first hop's body is still being sent when the
		// redirect is decided.
		_, _ = bufio.NewReader(conn).Peek(1)
		time.Sleep(50 * time.Millisecond)
	})
	mux.HandleFunc("/echo", func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		replayed.Store(true)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	engine := httpclient.NewEngine(httpclient.RedirectPolicy{})
	t.Cleanup(engine.CloseIdleConnections)

	for range 5 {
		trailer := http.Header{"X-Sum": nil}
		release := make(chan struct{})

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/start", nil)
		if err != nil {
			t.Fatal(err)
		}

		req.Body = &stallingBody{trailer: trailer, release: release}
		req.GetBody = func() (io.ReadCloser, error) {
			return &trailerSettingBody{trailer: trailer}, nil
		}
		req.ContentLength = -1
		req.Trailer = trailer

		resp, err := engine.RoundTrip(req)

		close(release)

		if resp != nil {
			_ = resp.Body.Close()

			t.Error("a response came back with the refusal")
		}

		var refused *httpclient.RedirectBodyError
		if !errors.As(err, &refused) {
			t.Fatalf("err = %v, want a *RedirectBodyError", err)
		}
	}

	if replayed.Load() {
		t.Error("the body declared with trailers was replayed")
	}
}

// eofTrailerBody yields one byte, then waits until answered is closed and sets X-Sum on trailer
// as it reports EOF, so the first hop writes the Trailer map while its redirect is decided.
type eofTrailerBody struct {
	trailer  http.Header
	answered <-chan struct{}
	sent     bool
}

func (b *eofTrailerBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		p[0] = 'a'

		return 1, nil
	}

	select {
	case <-b.answered:
	case <-time.After(5 * time.Second):
	}

	b.trailer["X-Sum"] = []string{"first-hop"}

	return 0, io.EOF
}

func (*eofTrailerBody) Close() error { return nil }

func TestEngineDecidesADeclaredTrailerRedirectWithoutReadingTheTrailerMap(t *testing.T) {
	t.Parallel()

	answered := make(chan chan struct{}, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)

			return
		}
		defer func() { _ = conn.Close() }()

		_, _ = buf.WriteString("HTTP/1.1 307 Temporary Redirect\r\nLocation: /echo\r\n" +
			"Content-Length: 0\r\nConnection: close\r\n\r\n")
		_ = buf.Flush()

		close(<-answered)

		_, _ = io.Copy(io.Discard, conn)
	}))
	t.Cleanup(server.Close)

	engine := httpclient.NewEngine(httpclient.RedirectPolicy{})
	t.Cleanup(engine.CloseIdleConnections)

	for range 10 {
		trailer := http.Header{"X-Sum": nil}
		done := make(chan struct{})
		answered <- done

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/start", nil)
		if err != nil {
			t.Fatal(err)
		}

		req.Body = &eofTrailerBody{trailer: trailer, answered: done}
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("a")), nil
		}
		req.ContentLength = -1
		req.Trailer = trailer

		resp, err := engine.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()

			t.Error("a response came back with the refusal")
		}

		var refused *httpclient.RedirectBodyError
		if !errors.As(err, &refused) {
			t.Fatalf("err = %v, want a *RedirectBodyError", err)
		}
	}
}

func TestRedirectPolicyTreatsLowercaseLocalhostAsItsOwnAuthority(t *testing.T) {
	t.Parallel()

	request := func(method, target string) *http.Request {
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader("payload-body")
		}

		req, err := http.NewRequestWithContext(t.Context(), method, target, body)
		if err != nil {
			t.Fatal(err)
		}

		return req
	}

	tests := []struct {
		name    string
		from    string
		to      string
		crosses bool
	}{
		{name: "localhost to LOCALHOST", from: "http://localhost:8080/start", to: "http://LOCALHOST:8080/end", crosses: true},
		{name: "Localhost to localhost", from: "http://Localhost:8080/start", to: "http://localhost:8080/end", crosses: true},
		{name: "LOCALHOST to Localhost", from: "http://LOCALHOST:8080/start", to: "http://Localhost:8080/end"},
		{name: "localhost to localhost", from: "http://localhost:8080/start", to: "http://localhost:8080/end"},
	}

	for _, tt := range tests {
		t.Run(tt.name+" GET", func(t *testing.T) {
			t.Parallel()

			req := request(http.MethodGet, tt.to)
			req.Header.Set("Authorization", "Bearer secret-token")
			req.Header.Set("Referer", tt.from)

			err := (httpclient.RedirectPolicy{}).CheckRedirect(req, []*http.Request{request(http.MethodGet, tt.from)})
			if err != nil {
				t.Fatalf("err = %v, want the redirect followed", err)
			}

			for _, name := range []string{"Authorization", "Referer"} {
				if kept := req.Header.Get(name) != ""; kept == tt.crosses {
					t.Errorf("%s kept = %v, want %v", name, kept, !tt.crosses)
				}
			}
		})

		t.Run(tt.name+" 307 replay", func(t *testing.T) {
			t.Parallel()

			err := (httpclient.RedirectPolicy{}).CheckRedirect(
				request(http.MethodPost, tt.to), []*http.Request{request(http.MethodPost, tt.from)})

			var refused *httpclient.RedirectBodyError
			if refusedReplay := errors.As(err, &refused); refusedReplay != tt.crosses {
				t.Errorf("err = %v, want refused with a *RedirectBodyError = %v", err, tt.crosses)
			}

			if !tt.crosses && err != nil {
				t.Errorf("err = %v, want the replay followed", err)
			}
		})
	}
}

func TestEngineDropsTheRefererOnARedirectThatLeavesThePreviousAuthority(t *testing.T) {
	t.Parallel()

	var referers atomic.Pointer[[]string]

	referers.Store(&[]string{})

	origin := httptest.NewUnstartedServer(nil)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/one":
			http.Redirect(w, r, "/two?token=SECRETTOKEN", http.StatusFound)
		default:
			http.Redirect(w, r, origin.URL+"/end", http.StatusFound)
		}
	}))
	t.Cleanup(other.Close)

	origin.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, other.URL+"/one", http.StatusFound)

			return
		}

		got := append(*referers.Load(), r.Header.Values("Referer")...)
		referers.Store(&got)
	})
	origin.Start()
	t.Cleanup(origin.Close)

	resp, err := get(t, httpclient.NewEngine(httpclient.RedirectPolicy{}), origin.URL+"/start")
	if err != nil {
		t.Fatalf("err = %v, want the redirects followed", err)
	}

	_ = readBody(t, resp)

	if got := *referers.Load(); len(got) != 0 {
		t.Errorf("Referer on the return to the original authority = %q, want none", got)
	}
}

func TestRedirectPolicyDropsTheRefererUnderAnySpellingWhenLeavingThePreviousAuthority(t *testing.T) {
	t.Parallel()

	request := func(target string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}

		return req
	}

	via := []*http.Request{
		request("http://a.example/"), request("http://b.example/"), request("http://b.example/?token=x"),
	}

	req := request("http://a.example/end")
	req.Header["referer"] = []string{"http://b.example/?token=x"}
	req.Header.Set("Referer", "http://b.example/?token=x")
	req.Header.Set("Authorization", "Bearer kept-on-the-original-authority")

	if err := (httpclient.RedirectPolicy{AllowOtherHosts: true}).CheckRedirect(req, via); err != nil {
		t.Fatalf("err = %v, want the redirect followed", err)
	}

	for _, key := range []string{"referer", "Referer"} {
		if got, ok := req.Header[key]; ok {
			t.Errorf("header key %q = %q, want it deleted", key, got)
		}
	}

	if got := req.Header.Get("Authorization"); got == "" {
		t.Error("Authorization was deleted on a redirect to the original authority")
	}
}

func TestRedirectPolicyKeepsTheRefererWithinThePreviousAuthority(t *testing.T) {
	t.Parallel()

	request := func(target string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}

		return req
	}

	req := request("https://example.com/b")
	req.Header.Set("Referer", "https://example.com/a")

	via := []*http.Request{request("https://example.com/"), request("https://example.com/a")}
	if err := (httpclient.RedirectPolicy{}).CheckRedirect(req, via); err != nil {
		t.Fatalf("err = %v, want the redirect followed", err)
	}

	if got := req.Header.Get("Referer"); got != "https://example.com/a" {
		t.Errorf("Referer = %q, want it kept", got)
	}
}

func TestEngineRefusesABodyReplayedToAnotherPort(t *testing.T) {
	t.Parallel()

	type received struct {
		body          string
		authorization string
	}

	newServers := func(t *testing.T, status int) (string, *atomic.Pointer[received]) {
		t.Helper()

		var got atomic.Pointer[received]

		target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			got.Store(&received{body: string(body), authorization: r.Header.Get("Authorization")})
		}))
		t.Cleanup(target.Close)

		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			http.Redirect(w, r, target.URL+"/landing", status)
		}))
		t.Cleanup(origin.Close)

		return origin.URL + "/start", &got
	}

	t.Run("refused by default", func(t *testing.T) {
		t.Parallel()

		start, got := newServers(t, http.StatusTemporaryRedirect)

		resp, err := httpclient.NewEngine(httpclient.RedirectPolicy{}).RoundTrip(newPost(t, start, "payload-body"))
		if resp != nil {
			_ = resp.Body.Close()

			t.Error("a response came back with the refusal")
		}

		var refused *httpclient.RedirectBodyError
		if !errors.As(err, &refused) {
			t.Fatalf("err = %v, want a *RedirectBodyError", err)
		}

		if refused.From == refused.To || !strings.HasSuffix(refused.Location, "/landing") {
			t.Errorf("refusal = %+v, want two authorities and the landing URL", refused)
		}

		if r := got.Load(); r != nil {
			t.Errorf("server on the other port received body %q", r.body)
		}
	})

	t.Run("followed with other hosts allowed", func(t *testing.T) {
		t.Parallel()

		start, got := newServers(t, http.StatusTemporaryRedirect)

		req := newPost(t, start, "payload-body")
		req.Header.Set("Authorization", "Bearer secret-token")

		resp, err := httpclient.NewEngine(httpclient.RedirectPolicy{AllowOtherHosts: true}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}

		_ = readBody(t, resp)

		r := got.Load()
		if r == nil || r.body != "payload-body" {
			t.Fatalf("server on the other port received %+v, want the body replayed", r)
		}

		if r.authorization != "" {
			t.Errorf("server on the other port received Authorization %q", r.authorization)
		}
	})

	t.Run("bodiless redirect followed", func(t *testing.T) {
		t.Parallel()

		start, got := newServers(t, http.StatusFound)

		resp, err := httpclient.NewEngine(httpclient.RedirectPolicy{}).RoundTrip(newPost(t, start, "payload-body"))
		if err != nil {
			t.Fatalf("err = %v, want the redirect without a body followed", err)
		}

		_ = readBody(t, resp)

		if r := got.Load(); r == nil || r.body != "" {
			t.Errorf("server on the other port received %+v, want an empty request", r)
		}
	})
}

func TestRedirectPolicyRefusesABodyReplayedToAnotherAuthority(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		policy   httpclient.RedirectPolicy
		original string
		host     string
		target   string
		wantFrom string
		wantTo   string
	}{
		{
			name:     "another port",
			original: "http://example.com/",
			target:   "http://example.com:8080/next",
			wantFrom: "example.com:80",
			wantTo:   "example.com:8080",
		},
		{
			name:     "another scheme on the same host and port",
			policy:   httpclient.RedirectPolicy{AllowInsecureDowngrade: true},
			original: "https://example.com:8443/",
			target:   "http://example.com:8443/next",
			wantFrom: "https://example.com:8443",
			wantTo:   "http://example.com:8443",
		},
		{
			name:     "another HTTP authority",
			original: "https://gateway.example/",
			host:     "tenant.example",
			target:   "https://gateway.example/next",
			wantFrom: "tenant.example:443",
			wantTo:   "gateway.example:443",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			original := newPost(t, tt.original, "payload")
			original.Host = tt.host

			req := newPost(t, tt.target, "payload")
			req.Header.Set("Authorization", "Bearer secret-token")

			err := tt.policy.CheckRedirect(req, []*http.Request{original})

			var refused *httpclient.RedirectBodyError
			if !errors.As(err, &refused) {
				t.Fatalf("err = %v, want a *RedirectBodyError", err)
			}

			if refused.From != tt.wantFrom || refused.To != tt.wantTo {
				t.Errorf("refusal = %+v, want from %s to %s", refused, tt.wantFrom, tt.wantTo)
			}

			if got := req.Header.Get("Authorization"); got == "" {
				t.Error("a refused redirect had its headers changed")
			}
		})
	}
}

func TestRedirectBodyErrorNamesBothAuthorities(t *testing.T) {
	t.Parallel()

	err := &httpclient.RedirectBodyError{From: "example.com:80", To: "example.com:8080", Location: "http://example.com:8080/"}

	for _, want := range []string{`"example.com:80"`, `"example.com:8080"`, "http://example.com:8080/"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Error() = %q, want it to contain %s", err.Error(), want)
		}
	}
}

func TestRedirectRefusalLeavesTheQueryAndFragmentOutOfTheLocation(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		original string
		target   string
		body     bool
	}{
		"another host": {
			original: "https://example.com/",
			target:   "https://other.example/obj?X-Amz-Signature=SECRETSIG#SECRETFRAG",
		},
		"https to http": {
			original: "https://example.com/",
			target:   "http://example.com/obj?X-Amz-Signature=SECRETSIG#SECRETFRAG",
		},
		"body to another port": {
			original: "http://example.com/",
			target:   "http://example.com:8080/obj?X-Amz-Signature=SECRETSIG#SECRETFRAG",
			body:     true,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			original, req := newPost(t, tt.original, ""), newPost(t, tt.target, "")
			if tt.body {
				original, req = newPost(t, tt.original, "payload"), newPost(t, tt.target, "payload")
			}

			err := httpclient.RedirectPolicy{}.CheckRedirect(req, []*http.Request{original})
			if err == nil {
				t.Fatal("the redirect was allowed")
			}

			for _, secret := range []string{"SECRETSIG", "SECRETFRAG", "?"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("Error() = %q, want the query and fragment left out", err.Error())
				}
			}

			if !strings.Contains(err.Error(), "/obj") {
				t.Errorf("Error() = %q, want the path kept", err.Error())
			}
		})
	}
}

func TestEngineRefusalOmitsTheQueryOfTheLocation(t *testing.T) {
	t.Parallel()

	server := newRedirectingServer(t, func(*http.Request) string {
		return "http://other.invalid/obj?X-Amz-Signature=SECRETSIG"
	})

	resp, err := get(t, httpclient.NewEngine(httpclient.RedirectPolicy{}), server.URL+"/")
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the refusal")
	}

	if err == nil {
		t.Fatal("the redirect to another host was followed")
	}

	var refused *httpclient.RedirectHostError
	if !errors.As(err, &refused) {
		t.Errorf("err = %v, want a *RedirectHostError", err)
	}

	if strings.Contains(err.Error(), "SECRETSIG") {
		t.Errorf("Error() = %q, want the query of the redirect left out", err.Error())
	}
}

func TestEngineSendsNoFragmentInTheRefererOfAFollowedRedirect(t *testing.T) {
	t.Parallel()

	var referer atomic.Pointer[[]string]

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/end", http.StatusFound)

			return
		}

		got := r.Header.Values("Referer")
		referer.Store(&got)
	}))
	t.Cleanup(server.Close)

	resp, err := get(t, httpclient.NewEngine(httpclient.RedirectPolicy{}), server.URL+"/start?page=1#access_token=SECRETTOKEN")
	if err != nil {
		t.Fatalf("err = %v, want the redirect followed", err)
	}

	_ = readBody(t, resp)

	got := referer.Load()
	if got == nil {
		t.Fatal("the redirect was not followed")
	}

	if want := []string{server.URL + "/start?page=1"}; len(*got) != 1 || (*got)[0] != want[0] {
		t.Errorf("Referer = %q, want %q", *got, want)
	}
}

func TestRedirectPolicyCutsTheRefererFragmentUnderAnySpelling(t *testing.T) {
	t.Parallel()

	request := func(target string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}

		return req
	}

	shared := []string{"https://example.com/a#token=one"}

	req := request("https://example.com/b")
	req.Header["referer"] = shared
	req.Header.Set("Referer", "https://example.com/a#token=two")

	if err := (httpclient.RedirectPolicy{}).CheckRedirect(req, []*http.Request{request("https://example.com/a")}); err != nil {
		t.Fatalf("err = %v, want the redirect followed", err)
	}

	for _, key := range []string{"referer", "Referer"} {
		if got := req.Header[key]; len(got) != 1 || got[0] != "https://example.com/a" {
			t.Errorf("header key %q = %q, want %q", key, got, "https://example.com/a")
		}
	}

	if shared[0] != "https://example.com/a#token=one" {
		t.Errorf("the slice the header was given = %q, want it unchanged", shared)
	}
}

// lateTrailerBody yields one byte, then sets X-Sum on trailer as it reports EOF after delay.
// Nothing orders that write with the decision of a redirect the response to the first byte
// prompts, so the race detector reports a policy that reads the map.
type lateTrailerBody struct {
	trailer http.Header
	delay   time.Duration
	sent    bool
}

func (b *lateTrailerBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		p[0] = 'a'

		return 1, nil
	}

	time.Sleep(b.delay)

	b.trailer["X-Sum"] = []string{"first-hop"}

	return 0, io.EOF
}

func (*lateTrailerBody) Close() error { return nil }

func TestRedirectPolicyRefusesATrailerBodyReplayWithoutAnEngineWithoutRacingTheBody(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)

			return
		}
		defer func() { _ = conn.Close() }()

		// The 307 carries a body, so net/http hands it to the client without first waiting for the
		// request's body to finish.
		_, _ = buf.WriteString("HTTP/1.1 307 Temporary Redirect\r\nLocation: /echo\r\n" +
			"Content-Length: 1\r\nConnection: close\r\n\r\nx")
		_ = buf.Flush()

		_, _ = io.Copy(io.Discard, conn)
	}))
	t.Cleanup(server.Close)

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)

	client := &http.Client{Transport: transport, CheckRedirect: httpclient.RedirectPolicy{}.CheckRedirect}

	for range 5 {
		trailer := http.Header{"X-Sum": nil}

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/start", nil)
		if err != nil {
			t.Fatal(err)
		}

		req.Body = &lateTrailerBody{trailer: trailer, delay: 50 * time.Millisecond}
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("a")), nil
		}
		req.ContentLength = -1
		req.Trailer = trailer

		resp, err := client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}

		var refused *httpclient.RedirectBodyError
		if !errors.As(err, &refused) {
			t.Fatalf("err = %v, want a *RedirectBodyError", err)
		}
	}
}

func TestRedirectPolicyNamesTrailerRefusalAuthoritiesWithTheSchemeOnlyWhenItAloneDiffers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		original string
		target   string
		wantFrom string
		wantTo   string
	}{
		{
			name:     "same scheme",
			original: "https://example.com/",
			target:   "https://example.com/next",
			wantFrom: "example.com:443",
			wantTo:   "example.com:443",
		},
		{
			name:     "same scheme in another case on an explicit port",
			original: "http://example.com:8080/",
			target:   "HTTP://example.com:8080/next",
			wantFrom: "example.com:8080",
			wantTo:   "example.com:8080",
		},
		{
			name:     "another scheme on the same host and port",
			original: "http://example.com:8443/",
			target:   "https://example.com:8443/next",
			wantFrom: "http://example.com:8443",
			wantTo:   "https://example.com:8443",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			original := newPost(t, tt.original, "payload")
			original.Trailer = http.Header{"X-Signature": nil}

			req := newPost(t, tt.target, "payload")

			err := httpclient.RedirectPolicy{AllowOtherHosts: true}.CheckRedirect(req, []*http.Request{original})

			var refused *httpclient.RedirectBodyError
			if !errors.As(err, &refused) {
				t.Fatalf("err = %v, want a *RedirectBodyError", err)
			}

			if refused.From != tt.wantFrom || refused.To != tt.wantTo {
				t.Errorf("refusal = %+v, want from %s to %s", refused, tt.wantFrom, tt.wantTo)
			}
		})
	}
}

// cookieHopRecorder is a RoundTripper that answers a request to from with a redirect to location
// and records the Cookie header and the Host of every other request it is given.
type cookieHopRecorder struct {
	from     string
	location string
	cookies  chan string
	hosts    chan string
}

func (h cookieHopRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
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

	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: req}, nil
}

func TestRedirectPolicySendsNoJarCookieOfTheOriginalHostAcrossASchemeRelativeRedirect(t *testing.T) {
	t.Parallel()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}

	jar.SetCookies(&url.URL{Scheme: "https", Host: "a.example"}, []*http.Cookie{{Name: "session", Value: "secret"}})

	recorder := cookieHopRecorder{
		from:     "a.example",
		location: "//b.example/x",
		cookies:  make(chan string, 1),
		hosts:    make(chan string, 1),
	}

	client := &http.Client{
		Transport:     recorder,
		Jar:           jar,
		CheckRedirect: httpclient.RedirectPolicy{AllowOtherHosts: true}.CheckRedirect,
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://a.example/", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Host = "a.example:443"

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if got := <-recorder.cookies; got != "" {
		t.Errorf("b.example received Cookie %q, want none", got)
	}

	if got := <-recorder.hosts; got != "b.example" {
		t.Errorf("b.example received Host %q, want %q", got, "b.example")
	}
}
