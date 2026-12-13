package httpclient_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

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

	var server *httptest.Server

	server = newRedirectingServer(t, func(*http.Request) string { return server.URL + "/" })

	resp, err := get(t, httpclient.NewEngine(httpclient.RedirectPolicy{MaxRedirects: 3}), server.URL+"/")
	if resp != nil {
		_ = resp.Body.Close()

		t.Error("a response came back with the error")
	}

	if err == nil || !strings.Contains(err.Error(), "stopped after 3 redirects") {
		t.Errorf("err = %v, want the redirect limit of 3", err)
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

	tenHops := make([]*http.Request, 10)
	for i := range tenHops {
		tenHops[i] = request("http://example.com/")
	}

	tests := []struct {
		name        string
		policy      httpclient.RedirectPolicy
		req         *http.Request
		via         []*http.Request
		wantRefusal bool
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
			name:    "default limit reached",
			req:     request("http://example.com/"),
			via:     tenHops,
			wantErr: true,
		},
		{
			name:   "limit raised",
			policy: httpclient.RedirectPolicy{MaxRedirects: 11},
			req:    request("http://example.com/"),
			via:    tenHops,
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
		})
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
