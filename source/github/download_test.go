package github_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/github"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/resilience"
)

const signature = "sig=signedsecret"

type downloader interface {
	Download(ctx context.Context, url string, w io.Writer, opts github.DownloadOptions) (int64, error)
}

// A downloadSite is an API server, a web server that redirects each path to the same one of the asset
// server with a signed query, and the asset server. The web server redirects /start to its own /f.
type downloadSite struct {
	api, web, asset *httptest.Server

	mu       sync.Mutex
	requests map[string][]*http.Request
}

func newDownloadSite(t *testing.T, asset http.HandlerFunc) *downloadSite {
	t.Helper()

	s := &downloadSite{requests: map[string][]*http.Request{}}
	serve := func(name string, handler http.HandlerFunc) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			s.requests[name] = append(s.requests[name], r)
			s.mu.Unlock()

			handler(w, r)
		}))
		t.Cleanup(server.Close)

		return server
	}

	s.api = serve("api", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	s.asset = serve("asset", asset)
	s.web = serve("web", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/f", http.StatusFound)

			return
		}

		http.Redirect(w, r, s.asset.URL+r.URL.Path+"?"+signature, http.StatusFound)
	})

	return s
}

func (s *downloadSite) received(name string) []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.requests[name]
}

// clients returns a client of each type, the one with writes with a credential that authorizes every
// request it sees.
func (s *downloadSite) clients(t *testing.T, opts ...github.Option) map[string]downloader {
	t.Helper()

	opts = append([]github.Option{github.WithAPIURL(s.api.URL), github.WithWebURL(s.web.URL)}, opts...)

	reader, err := github.NewReadClient("tool", "", opts...)
	if err != nil {
		t.Fatal(err)
	}

	client, err := github.NewClient("tool", authorizing{}, opts...)
	if err != nil {
		t.Fatal(err)
	}

	return map[string]downloader{"ReadClient": reader, "Client": client}
}

func serving(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

// streaming sends body with no Content-Length.
func streaming(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, body)
	}
}

// stalling sends the start of a body and then nothing until the client leaves.
func stalling(w http.ResponseWriter, r *http.Request) {
	_, _ = io.WriteString(w, "start")
	_ = http.NewResponseController(w).Flush()

	<-r.Context().Done()
}

func newJar(t *testing.T, urls ...string) http.CookieJar {
	t.Helper()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}

		jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "secret"}})
	}

	return jar
}

func TestADownloadSendsNoCredentialToAnyHost(t *testing.T) {
	var site *downloadSite

	site = newDownloadSite(t, func(w http.ResponseWriter, r *http.Request) {
		// A second redirect, within the asset host, with userinfo in its Location.
		if r.URL.Path == "/f" {
			location := strings.Replace(site.asset.URL, "//", "//user:secret@", 1) + "/g?" + signature
			http.Redirect(w, r, location, http.StatusFound)

			return
		}

		_, _ = io.WriteString(w, "file")
	})

	for name, client := range site.clients(t, github.WithHTTPClient(&http.Client{Jar: newJar(t, site.web.URL, site.asset.URL)})) {
		var out bytes.Buffer
		if n, err := client.Download(t.Context(), site.web.URL+"/start?first=secret", &out, github.DownloadOptions{MaxBytes: 4}); n != 4 || err != nil || out.String() != "file" {
			t.Errorf("%s: Download() = %d, %v with %q written", name, n, err, out.String())
		}
	}

	if got := site.received("api"); len(got) != 0 {
		t.Errorf("the API received %d requests", len(got))
	}

	web, asset := site.received("web"), site.received("asset")
	if len(web) != 4 || len(asset) != 4 {
		t.Fatalf("the web host received %d requests and the asset host %d, want 4 and 4", len(web), len(asset))
	}

	for _, r := range append(web, asset...) {
		for _, header := range []string{"Authorization", "Cookie", "Referer"} {
			if got := r.Header.Get(header); got != "" {
				t.Errorf("%s received %s: %s", r.URL.Path, header, got)
			}
		}

		if r.UserAgent() != "tool" {
			t.Errorf("%s received the user agent %q", r.URL.Path, r.UserAgent())
		}
	}
}

func TestTheSignedQueryIsInNoErrorAndNoLogRecord(t *testing.T) {
	// One recorder is behind both the logger of a client and the default one.
	records := logtest.New()
	before := slog.Default()

	slog.SetDefault(slog.New(records))
	t.Cleanup(func() { slog.SetDefault(before) })

	// redirectingTo answers with a Location as it is written, one that does not parse included.
	redirectingTo := func(location string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
		}
	}
	failed := func(err error) bool { return err != nil }

	tests := map[string]struct {
		asset http.HandlerFunc
		check func(error) bool
	}{
		"a refused status": {
			func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprintf(w, `{"message": "cannot serve %s"}`, r.URL)
			},
			func(err error) bool { return errors.Is(err, github.ErrForbidden) },
		},
		"a broken body": {
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				_, _ = io.WriteString(w, "start")
				_ = http.NewResponseController(w).Flush()

				panic(http.ErrAbortHandler)
			},
			func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) },
		},
		"a malformed trailer": {
			func(w http.ResponseWriter, r *http.Request) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					return
				}

				_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nstart\r\n0\r\n%s\r\n\r\n", r.URL.RawQuery)
				_ = conn.Close()
			},
			func(err error) bool { return err != nil },
		},
		"a timeout in the body": {
			stalling,
			func(err error) bool { return errors.Is(err, context.DeadlineExceeded) },
		},
		"a timeout before the headers": {
			func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
			func(err error) bool { return errors.Is(err, context.DeadlineExceeded) },
		},
		"a Location that does not parse":  {redirectingTo("http://assets.example/%zz?" + signature), failed},
		"a space in the userinfo":         {redirectingTo("http://user:signedsecret ss@assets.example/f"), failed},
		"a slash in the userinfo":         {redirectingTo("http://user:signedsecret/ret@assets.example/f"), failed},
		"a question mark in the userinfo": {redirectingTo("http://user:signedsecret?ss@assets.example/f"), failed},
		"too many redirects": {
			func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, r.URL.String(), http.StatusFound) },
			func(err error) bool {
				var limit *httpclient.RedirectLimitError

				return errors.As(err, &limit) && !strings.Contains(limit.Location, signature)
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			site := newDownloadSite(t, tt.asset)

			clients := site.clients(t, github.WithLogger(logging.Wrap(records, logging.HandlerOptions{})))
			clients["a client with no logger"] = site.clients(t)["Client"]

			for kind, client := range clients {
				_, err := client.Download(t.Context(), site.web.URL+"/f", io.Discard,
					github.DownloadOptions{MaxBytes: 1000, Timeout: 3 * time.Second})
				if !tt.check(err) {
					t.Errorf("%s: error = %v", kind, err)
				}

				if text := fmt.Sprintf("%v %+v %#v", err, err, err); strings.Contains(text, "signedsecret") {
					t.Errorf("%s: the error holds the signed query: %s", kind, text)
				}

				var sent *url.Error
				if errors.As(err, &sent) {
					t.Errorf("%s: the chain of the error holds %v", kind, sent)
				}
			}

			if got := records.Records(); len(site.received("asset")) == 0 || len(got) != 0 {
				t.Errorf("the asset host received %d requests, and the records are %v, want none", len(site.received("asset")), got)
			}
		})
	}
}

func TestADownloadRefusesARedirectFromHTTPSToHTTP(t *testing.T) {
	site := newDownloadSite(t, serving("file"))

	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, site.asset.URL+"/f?"+signature, http.StatusFound)
	}))
	t.Cleanup(secure.Close)

	for name, client := range site.clients(t, github.WithHTTPClient(secure.Client())) {
		n, err := client.Download(t.Context(), secure.URL+"/f", io.Discard, github.DownloadOptions{MaxBytes: 10})

		var scheme *httpclient.RedirectSchemeError
		if n != 0 || !errors.As(err, &scheme) || scheme.Location != site.asset.URL+"/f" || strings.Contains(err.Error(), "signedsecret") {
			t.Errorf("%s: Download() = %d, %v, want a *RedirectSchemeError without the query", name, n, err)
		}
	}

	if got := site.received("asset"); len(got) != 0 {
		t.Errorf("the asset host received %d requests", len(got))
	}
}

func TestADownloadIsCapped(t *testing.T) {
	tests := map[string]struct {
		asset    http.HandlerFunc
		maxBytes int64
		want     string
		refused  bool
	}{
		"a longer Content-Length":               {serving("12345"), 4, "", true},
		"a longer body with no Content-Length":  {streaming("12345"), 4, "1234", true},
		"a body of the cap":                     {serving("1234"), 4, "1234", false},
		"one of the cap with no Content-Length": {streaming("1234"), 4, "1234", false},
		"an empty body":                         {serving(""), 4, "", false},
		"the largest cap":                       {streaming("1234"), math.MaxInt64, "1234", false},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			site := newDownloadSite(t, tt.asset)

			for kind, client := range site.clients(t) {
				var out bytes.Buffer

				n, err := client.Download(t.Context(), site.web.URL+"/f", &out, github.DownloadOptions{MaxBytes: tt.maxBytes})

				var tooLarge *httpclient.ResponseTooLargeError
				if errors.As(err, &tooLarge) != tt.refused || !tt.refused && err != nil || tt.refused && tooLarge.Limit != tt.maxBytes {
					t.Errorf("%s: error = %v, want a refusal: %t", kind, err, tt.refused)
				}

				if out.String() != tt.want || n != int64(len(tt.want)) {
					t.Errorf("%s: %d and %q written, want %q", kind, n, out.String(), tt.want)
				}
			}
		})
	}
}

func TestADownloadThatStallsEndsAtTheEarlierDeadline(t *testing.T) {
	const short, long = 200 * time.Millisecond, time.Minute

	site := newDownloadSite(t, stalling)

	for name, tt := range map[string]struct{ timeout, ctx time.Duration }{
		"the Timeout":                  {short, long},
		"the context":                  {long, short},
		"the context, with no Timeout": {0, short},
	} {
		for kind, client := range site.clients(t) {
			ctx, cancel := context.WithTimeout(t.Context(), tt.ctx)

			var out bytes.Buffer

			start := time.Now()
			_, err := client.Download(ctx, site.web.URL+"/f", &out, github.DownloadOptions{MaxBytes: 1000, Timeout: tt.timeout})

			cancel()

			var refusal *resilience.RefusalError
			if errors.As(err, &refusal) != (tt.timeout == short) {
				t.Errorf("%s, %s: error = %v, want a refusal only at the Timeout", name, kind, err)
			}

			if !errors.Is(err, context.DeadlineExceeded) || out.String() != "start" || time.Since(start) > long/2 {
				t.Errorf("%s, %s: error = %v after %s with %q written", name, kind, err, time.Since(start), out.String())
			}
		}
	}
}

// A lateFailingWriter fails with err once delay has passed.
type lateFailingWriter struct {
	delay time.Duration
	err   error
}

func (w lateFailingWriter) Write([]byte) (int, error) {
	time.Sleep(w.delay)

	return 0, w.err
}

func TestTheErrorOfAWriterIsKeptPastTheDeadline(t *testing.T) {
	const short = 200 * time.Millisecond

	site := newDownloadSite(t, serving("file"))
	failure := errors.New("disk full")

	for kind, client := range site.clients(t) {
		w := lateFailingWriter{delay: 2 * short, err: failure}

		_, err := client.Download(t.Context(), site.web.URL+"/f", w, github.DownloadOptions{MaxBytes: 1000, Timeout: short})
		if !errors.Is(err, failure) {
			t.Errorf("%s: Download() error = %v, want %v", kind, err, failure)
		}
	}
}

type countingTransport struct {
	mu    sync.Mutex
	hosts []string
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.hosts = append(c.hosts, r.URL.Host)
	c.mu.Unlock()

	return http.DefaultTransport.RoundTrip(r)
}

func TestADownloadUsesTheCallersClientAndLeavesItAsItIs(t *testing.T) {
	site := newDownloadSite(t, serving("file"))
	refusal := errors.New("not this one")
	transport, jar := &countingTransport{}, newJar(t)
	own := &http.Client{Transport: transport, Jar: jar, Timeout: time.Minute, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		if r.URL.Path == "/refused" {
			return fmt.Errorf("%s: %w", r.URL, refusal)
		}

		return nil
	}}

	for name, client := range site.clients(t, github.WithHTTPClient(own)) {
		transport.hosts = nil

		if _, err := client.Download(t.Context(), site.web.URL+"/f", io.Discard, github.DownloadOptions{MaxBytes: 4}); err != nil {
			t.Errorf("%s: %v", name, err)
		}

		if len(transport.hosts) != 2 {
			t.Errorf("%s: the transport sent to %v, want the web host and the asset host", name, transport.hosts)
		}

		_, err := client.Download(t.Context(), site.web.URL+"/refused", io.Discard, github.DownloadOptions{MaxBytes: 4})
		if !errors.Is(err, refusal) || strings.Contains(err.Error(), "signedsecret") || len(transport.hosts) != 3 {
			t.Errorf("%s: error = %v after sending to %v, want the caller's refusal, sent once", name, err, transport.hosts)
		}
	}

	if own.Transport != transport || own.Jar != jar || own.Timeout != time.Minute ||
		own.CheckRedirect(&http.Request{URL: &url.URL{Path: "/refused"}}, nil) == nil {
		t.Errorf("the caller's client is %+v", own)
	}
}

func TestADownloadThatCannotBeSentIsRefusedWithoutQuotingItsURL(t *testing.T) {
	site := newDownloadSite(t, serving("file"))

	for name, tt := range map[string]struct {
		url  string
		opts github.DownloadOptions
	}{
		"no cap":               {site.web.URL, github.DownloadOptions{}},
		"a negative cap":       {site.web.URL, github.DownloadOptions{MaxBytes: -1}},
		"a negative Timeout":   {site.web.URL, github.DownloadOptions{MaxBytes: 1, Timeout: -1}},
		"userinfo":             {strings.Replace(site.web.URL, "//", "//signedsecret@", 1), github.DownloadOptions{MaxBytes: 1}},
		"a URL with a mistake": {"http://a.example/%zz?" + signature, github.DownloadOptions{MaxBytes: 1}},
		"a relative URL":       {"/f?" + signature, github.DownloadOptions{MaxBytes: 1}},
		"another scheme":       {"file:///f?" + signature, github.DownloadOptions{MaxBytes: 1}},
	} {
		for kind, client := range site.clients(t) {
			n, err := client.Download(t.Context(), tt.url, io.Discard, tt.opts)
			if n != 0 || err == nil || strings.Contains(err.Error(), "signedsecret") {
				t.Errorf("%s, %s: Download() = %d, %v", name, kind, n, err)
			}
		}
	}

	if got := site.received("web"); len(got) != 0 {
		t.Errorf("the web host received %d requests", len(got))
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestTheErrorOfTheWriterIsReturned(t *testing.T) {
	site := newDownloadSite(t, serving("file"))
	full := errors.New("the disk is full")

	for name, client := range site.clients(t) {
		if n, err := client.Download(t.Context(), site.web.URL+"/f", failingWriter{full}, github.DownloadOptions{MaxBytes: 4}); n != 0 || !errors.Is(err, full) {
			t.Errorf("%s: Download() = %d, %v, want the error of the writer", name, n, err)
		}
	}
}
