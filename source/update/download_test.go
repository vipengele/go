package update

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/validate"
	"go.vipengele.org/update/asset"
	"go.vipengele.org/update/internal/minisigntest"
	"go.vipengele.org/update/updatetest"
)

const (
	dlTag           = "v1.2.3"
	dlArchiveName   = "tool_linux_amd64.tar.gz"
	dlChecksumsName = "checksums.txt"
	dlArchivePath   = "/download/" + dlTag + "/" + dlArchiveName
	dlChecksumsPath = "/download/" + dlTag + "/" + dlChecksumsName
	dlContent       = "the bytes of the release archive"
)

// sha256Hex is the lower-case hex SHA-256 digest of s.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// dlChecksums is a checksums file listing dlContent for the archive and another asset besides.
func dlChecksums() string {
	return sha256Hex("other") + "  tool_darwin_arm64.tar.gz\n" + sha256Hex(dlContent) + "  " + dlArchiveName + "\n"
}

// fakeAssets is an httptest server answering each of its paths with a handler of its own and
// counting the requests each path receives. A path it has no handler for answers 418.
type fakeAssets struct {
	server *httptest.Server
	mu     sync.Mutex
	calls  map[string]int
}

// newFakeAssets starts a fakeAssets serving routes, a handler per request path, and closes it when
// the test ends.
func newFakeAssets(t *testing.T, routes map[string]http.HandlerFunc) *fakeAssets {
	t.Helper()

	f := &fakeAssets{calls: map[string]int{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls[r.URL.Path]++
		f.mu.Unlock()

		h, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		h(w, r)
	}))
	t.Cleanup(f.server.Close)

	return f
}

// newFakeRelease starts a fakeAssets serving the archive and the checksums file at dlArchivePath
// and dlChecksumsPath. A nil handler serves the matching file in full, with a Content-Length.
func newFakeRelease(t *testing.T, checksums, archive http.HandlerFunc) *fakeAssets {
	t.Helper()

	if checksums == nil {
		checksums = serveBody(dlChecksums())
	}
	if archive == nil {
		archive = serveBody(dlContent)
	}

	return newFakeAssets(t, map[string]http.HandlerFunc{dlChecksumsPath: checksums, dlArchivePath: archive})
}

// url is the address of path on the server.
func (f *fakeAssets) url(path string) string {
	return f.server.URL + path
}

// count is the number of requests path has received.
func (f *fakeAssets) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

// selection is a listed Selection of the archive and the checksums file at their default paths,
// with no Size.
func (f *fakeAssets) selection() Selection {
	return Selection{
		Tag:       dlTag,
		Archive:   Asset{Name: dlArchiveName, URL: f.url(dlArchivePath)},
		Checksums: Asset{Name: dlChecksumsName, URL: f.url(dlChecksumsPath)},
	}
}

// config is a valid Config for unsigned releases, as the server publishes no signature, whose
// temporary files go to dir and whose requests go through the server's client.
func (f *fakeAssets) config(t *testing.T, dir string) Config {
	t.Helper()

	c := validConfig(t.TempDir())
	c.TrustedKeys = nil
	c.AllowUnsigned = true
	c.TempDir = dir
	c.HTTPClient = f.server.Client()

	return c
}

// serveBody answers 200 with body and its Content-Length.
func serveBody(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = io.WriteString(w, body)
	}
}

// serveChunked answers 200 with no Content-Length, flushing after each chunk.
func serveChunked(chunks ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for _, c := range chunks {
			_, _ = io.WriteString(w, c)
			w.(http.Flusher).Flush()
		}
	}
}

// serveChunkedWithLength answers 200 with the Content-Length of every chunk together, flushing
// after each chunk.
func serveChunkedWithLength(chunks ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(strings.Join(chunks, ""))))
		serveChunked(chunks...)(w, r)
	}
}

// serveTruncated answers 200 announcing a Content-Length of length but sends only body, so the
// client reads an unexpected EOF.
func serveTruncated(length int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(length))
		_, _ = io.WriteString(w, body)
	}
}

// redirectHandler answers a 302 to location.
func redirectHandler(location string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, location, http.StatusFound)
	}
}

// progressCall is one call to a WithProgress callback.
type progressCall struct {
	done, total int64
}

// recordProgress returns a WithProgress option recording every call into calls.
func recordProgress(calls *[]progressCall) DownloadOption {
	return WithProgress(func(done, total int64) {
		*calls = append(*calls, progressCall{done, total})
	})
}

// assertMonotonic fails when done decreases between two calls.
func assertMonotonic(t *testing.T, calls []progressCall) {
	t.Helper()
	for i := 1; i < len(calls); i++ {
		if calls[i].done < calls[i-1].done {
			t.Errorf("progress calls %v: done decreases at %d", calls, i)
		}
	}
}

func TestDownloadSucceeds(t *testing.T) {
	t.Parallel()

	n := int64(len(dlContent))

	tests := []struct {
		name      string
		checksums http.HandlerFunc
		archive   http.HandlerFunc
		sel       func(*Selection)
		cfg       func(*Config)
	}{
		{name: "content length", archive: serveBody(dlContent)},
		{name: "chunked", archive: serveChunked(dlContent[:5], dlContent[5:])},
		{
			name:    "chunked with a larger size hint",
			archive: serveChunked(dlContent),
			sel:     func(s *Selection) { s.Archive.Size = 1000 },
		},
		{
			name:    "content length with a smaller size hint",
			archive: serveBody(dlContent),
			sel:     func(s *Selection) { s.Archive.Size = 3 },
		},
		{
			name:    "content length within the cap and a size hint above it",
			archive: serveBody(dlContent),
			sel:     func(s *Selection) { s.Archive.Size = n + 1 },
			cfg:     func(c *Config) { c.MaxDownloadBytes = n },
		},
		{
			name:    "content length at the cap",
			archive: serveBody(dlContent),
			cfg:     func(c *Config) { c.MaxDownloadBytes = n },
		},
		{
			name:    "size hint at the cap",
			archive: serveChunked(dlContent),
			sel:     func(s *Selection) { s.Archive.Size = n },
			cfg:     func(c *Config) { c.MaxDownloadBytes = n },
		},
		{
			name:    "streamed at the cap",
			archive: serveChunked(dlContent),
			cfg:     func(c *Config) { c.MaxDownloadBytes = n },
		},
		{
			name:    "content length under a cap of MaxInt64",
			archive: serveBody(dlContent),
			cfg:     func(c *Config) { c.MaxDownloadBytes = math.MaxInt64 },
		},
		{
			name:    "streamed under a cap of MaxInt64",
			archive: serveChunked(dlContent),
			cfg:     func(c *Config) { c.MaxDownloadBytes = math.MaxInt64 },
		},
		{
			name: "checksums size hint at the cap",
			sel:  func(s *Selection) { s.Checksums.Size = maxChecksumsBytes },
		},
		{
			name:      "checksums content length at the cap",
			checksums: serveBody(dlChecksums() + strings.Repeat("\n", maxChecksumsBytes-len(dlChecksums()))),
		},
		{
			name: "default temporary file prefix",
			cfg:  func(c *Config) { c.TempPrefix = "" },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeRelease(t, tc.checksums, tc.archive)
			dir := t.TempDir()
			cfg := f.config(t, dir)
			cfg.TempPrefix = "tool-update-"
			if tc.cfg != nil {
				tc.cfg(&cfg)
			}
			sel := f.selection()
			if tc.sel != nil {
				tc.sel(&sel)
			}

			a, err := cfg.Download(context.Background(), sel)
			if err != nil {
				t.Fatalf("Download() error = %v", err)
			}
			assertVerifiedArchive(t, a, dir)
			wantPrefix := cfg.TempPrefix
			if wantPrefix == "" {
				wantPrefix = "atk-update-"
			}
			if base := filepath.Base(a.Name()); !strings.HasPrefix(base, wantPrefix) {
				t.Errorf("Name base = %q, want the prefix %q", base, wantPrefix)
			}

			if err := a.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			assertDirEmpty(t, dir)
		})
	}
}

// assertVerifiedArchive checks that a holds dlContent at offset 0 in dir.
func assertVerifiedArchive(t *testing.T, a *Archive, dir string) {
	t.Helper()

	if got := filepath.Dir(a.Name()); got != dir {
		t.Errorf("Name dir = %q, want %q", got, dir)
	}
	if got, want := a.Size(), int64(len(dlContent)); got != want {
		t.Errorf("Size = %d, want %d", got, want)
	}
	off, err := a.Seek(0, io.SeekCurrent)
	if err != nil || off != 0 {
		t.Errorf("offset = %d, %v; want 0", off, err)
	}
	got, err := io.ReadAll(a)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != dlContent {
		t.Errorf("content = %q, want %q", got, dlContent)
	}
}

func TestDownloadFollowsRedirects(t *testing.T) {
	t.Parallel()

	var f *fakeAssets
	f = newFakeAssets(t, map[string]http.HandlerFunc{
		"/redirect/archive":   func(w http.ResponseWriter, r *http.Request) { redirectHandler(f.url(dlArchivePath))(w, r) },
		"/redirect/checksums": func(w http.ResponseWriter, r *http.Request) { redirectHandler(f.url(dlChecksumsPath))(w, r) },
		dlArchivePath:         serveBody(dlContent),
		dlChecksumsPath:       serveBody(dlChecksums()),
	})
	dir := t.TempDir()
	sel := f.selection()
	sel.Archive.URL = f.url("/redirect/archive")
	sel.Checksums.URL = f.url("/redirect/checksums")

	a, err := f.config(t, dir).Download(context.Background(), sel)
	if err != nil {
		t.Fatalf("Download() error = %v", err)
	}
	assertVerifiedArchive(t, a, dir)
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertDirEmpty(t, dir)
	for _, p := range []string{"/redirect/archive", "/redirect/checksums", dlArchivePath, dlChecksumsPath} {
		if got := f.count(p); got != 1 {
			t.Errorf("requests to %s = %d, want 1", p, got)
		}
	}
}

// assertNoSecret fails the test when secret is in the text of err, of an error in its chain, or in
// what a formatting verb prints of one.
func assertNoSecret(t *testing.T, err error, secret string) {
	t.Helper()

	for _, text := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		if strings.Contains(text, secret) {
			t.Errorf("%T holds the secret: %s", err, text)
		}
	}

	// The chain is walked one error at a time.
	switch e := err.(type) {
	case interface{ Unwrap() error }:
		if next := e.Unwrap(); next != nil {
			assertNoSecret(t, next, secret)
		}
	case interface{ Unwrap() []error }:
		for _, next := range e.Unwrap() {
			assertNoSecret(t, next, secret)
		}
	}
}

func TestDownloadErrorHoldsNoRedirectURL(t *testing.T) {
	t.Parallel()

	const (
		secret = "s3cr3t"
		query  = "?sig=" + secret
	)

	// A listener closed at once leaves a port that refuses connections.
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	untrusted := httptest.NewUnstartedServer(http.NotFoundHandler())
	untrusted.Config.ErrorLog = log.New(io.Discard, "", 0)
	untrusted.StartTLS()
	t.Cleanup(untrusted.Close)

	tests := []struct {
		name     string
		location string
		// dialErr, when set, is the error of connecting to the closed port.
		dialErr     error
		wantText    string
		wantIs      error
		wantTimeout bool
	}{
		{name: "refused connection", location: "http://" + closed + "/asset" + query, wantText: "dial tcp " + closed},
		{
			name:        "network timeout",
			location:    "http://" + closed + "/asset" + query,
			dialErr:     &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded},
			wantText:    "timed out",
			wantIs:      os.ErrDeadlineExceeded,
			wantTimeout: true,
		},
		{
			name:        "expired deadline",
			location:    "http://" + closed + "/asset" + query,
			dialErr:     context.DeadlineExceeded,
			wantText:    "timed out",
			wantIs:      context.DeadlineExceeded,
			wantTimeout: true,
		},
		{
			name:     "cancellation",
			location: "http://" + closed + "/asset" + query,
			dialErr:  context.Canceled,
			wantText: "context canceled",
			wantIs:   context.Canceled,
		},
		{name: "untrusted certificate", location: untrusted.URL + "/asset" + query, wantText: "tls: failed to verify certificate"},
		{name: "Location that does not parse", location: "http://[::1/asset" + query, wantText: "its cause is withheld"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeRelease(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", tc.location)
				w.WriteHeader(http.StatusFound)
			})
			dir := t.TempDir()
			cfg := f.config(t, dir)
			cfg.HTTPClient = &http.Client{Transport: &http.Transport{
				DisableKeepAlives: true,
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					if addr == closed && tc.dialErr != nil {
						return nil, tc.dialErr
					}

					return (&net.Dialer{}).DialContext(ctx, network, addr)
				},
			}}

			a, err := cfg.Download(context.Background(), f.selection())
			if err == nil {
				_ = a.Close()
				t.Fatal("Download() error = nil, want one")
			}

			assertNoSecret(t, err, secret)

			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				t.Errorf("err = %v, want no *url.Error in its chain", err)
			}
			if want := "update: GET " + f.url(dlArchivePath) + ": "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("err = %q, want the prefix %q", err, want)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("err = %q, want it to hold %q", err, tc.wantText)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("errors.Is(%v, %v) = false, want true", err, tc.wantIs)
			}
			var timeoutErr *TimeoutError
			if got := errors.As(err, &timeoutErr); got != tc.wantTimeout {
				t.Errorf("err = %v, is a *TimeoutError = %t, want %t", err, got, tc.wantTimeout)
			}
			assertDirEmpty(t, dir)
		})
	}
}

// roundTripperFunc is an [http.RoundTripper] made of a function.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// failingBody is a response body whose every read fails with err.
type failingBody struct{ err error }

func (b failingBody) Read([]byte) (int, error) { return 0, b.err }

func (failingBody) Close() error { return nil }

// downloadError returns the error of downloading sel, failing the test when there is none.
func downloadError(t *testing.T, cfg Config, sel Selection) error {
	t.Helper()

	a, err := cfg.Download(context.Background(), sel)
	if err == nil {
		_ = a.Close()
		t.Fatal("Download() error = nil, want one")
	}

	return err
}

func TestDownloadRedirectedStatusHoldsNoBody(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t"

	f := newFakeAssets(t, map[string]http.HandlerFunc{
		dlChecksumsPath: serveBody(dlChecksums()),
		dlArchivePath:   redirectHandler("/signed?sig=" + secret),
		"/signed": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "denied: "+r.URL.RawQuery)
		},
	})

	err := downloadError(t, f.config(t, t.TempDir()), f.selection())
	assertNoSecret(t, err, secret)
	wantStatus(dlArchivePath, http.StatusForbidden, "")(t, f, err)
}

func TestDownloadBodyErrorHoldsNoRedirectURL(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t"

	quoting := errors.New("reading /signed?sig=" + secret)

	causes := []struct {
		name        string
		err         error
		wantText    string
		wantTimeout bool
	}{
		{name: "unknown cause", err: quoting, wantText: "its cause is withheld"},
		{name: "wrapped io.EOF", err: fmt.Errorf("reading /signed?sig=%s: %w", secret, io.EOF), wantText: "EOF"},
		{
			name:        "timeout",
			err:         &url.Error{Op: "Get", URL: "/signed?sig=" + secret, Err: os.ErrDeadlineExceeded},
			wantText:    "the request timed out",
			wantTimeout: true,
		},
	}

	for _, path := range []string{dlArchivePath, dlChecksumsPath} {
		for _, tc := range causes {
			t.Run(filepath.Base(path)+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				redirect := redirectHandler("/signed?sig=" + secret)
				f := newFakeRelease(t, nil, redirect)
				if path == dlChecksumsPath {
					f = newFakeRelease(t, redirect, nil)
				}

				dir := t.TempDir()
				cfg := f.config(t, dir)
				base := cfg.HTTPClient.Transport
				cfg.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path != "/signed" {
						return base.RoundTrip(r)
					}

					return &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: failingBody{tc.err}, Request: r}, nil
				})}

				err := downloadError(t, cfg, f.selection())
				assertNoSecret(t, err, secret)
				if !strings.Contains(err.Error(), tc.wantText) {
					t.Errorf("err = %q, want it to hold %q", err, tc.wantText)
				}
				if !errors.Is(err, tc.err) {
					t.Errorf("errors.Is(%v, the read error) = false, want true", err)
				}
				var timeoutErr *TimeoutError
				if got := errors.As(err, &timeoutErr); got != tc.wantTimeout {
					t.Errorf("err = %v, is a *TimeoutError = %t, want %t", err, got, tc.wantTimeout)
				}

				// A *TimeoutError is a net.Error itself, so its cause is the one asked.
				cause := err
				if timeoutErr != nil {
					cause = timeoutErr.Err
				}
				var netErr *requestError
				if !errors.As(cause, &netErr) {
					t.Fatalf("errors.As(%v) found no *requestError", cause)
				}
				if netErr.Timeout() != tc.wantTimeout || netErr.Temporary() != tc.wantTimeout {
					t.Errorf("Timeout() = %t, Temporary() = %t, want both %t", netErr.Timeout(), netErr.Temporary(), tc.wantTimeout)
				}
				assertDirEmpty(t, dir)
			})
		}
	}
}

func TestDownloadUnfollowedRedirectKeepsNoBody(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t"

	f := newFakeRelease(t, nil, redirectHandler("/signed?sig="+secret))
	cfg := f.config(t, t.TempDir())
	cfg.HTTPClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	assertNoSecret(t, downloadError(t, cfg, f.selection()), secret)
}

// refusedRedirectError is the error of a caller's CheckRedirect.
type refusedRedirectError struct {
	location string
	err      error
}

func (e *refusedRedirectError) Error() string { return "policy refuses " + e.location }

func (e *refusedRedirectError) Unwrap() error { return e.err }

func TestDownloadRedirectRefusedByTheCaller(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t"

	tests := []struct {
		name string
		err  error
	}{
		{name: "plain"},
		{name: "wrapping a *url.Error", err: &url.Error{Op: "Get", URL: "/signed?sig=" + secret, Err: io.EOF}},
		{name: "wrapping ErrUseLastResponse", err: http.ErrUseLastResponse},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeRelease(t, nil, redirectHandler("/signed?sig="+secret))
			cfg := f.config(t, t.TempDir())
			cfg.HTTPClient.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
				return &refusedRedirectError{location: r.URL.String(), err: tc.err}
			}

			err := downloadError(t, cfg, f.selection())
			assertNoSecret(t, err, secret)
			if want := "policy refuses " + f.url("/signed"); !strings.HasSuffix(err.Error(), want) {
				t.Errorf("err = %q, want the suffix %q", err, want)
			}
			var refused *refusedRedirectError
			if !errors.As(err, &refused) {
				t.Errorf("errors.As(%v) did not find the caller's error", err)
			}
			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				t.Errorf("err = %v, want no *url.Error in its chain", err)
			}
			if got := f.count("/signed"); got != 0 {
				t.Errorf("requests to the refused location = %d, want 0", got)
			}
		})
	}
}

func TestDownloadRefusalHoldsNoUserinfo(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t"

	var f *fakeAssets
	f = newFakeRelease(t, nil, func(w http.ResponseWriter, r *http.Request) {
		redirectHandler(strings.Replace(f.url("/signed"), "://", "://user:"+secret+"@", 1))(w, r)
	})
	cfg := f.config(t, t.TempDir())
	cfg.HTTPClient.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
		return &refusedRedirectError{location: r.URL.String()}
	}

	err := downloadError(t, cfg, f.selection())
	assertNoSecret(t, err, secret)
	if want := "update: GET " + f.url(dlArchivePath) + ": policy refuses " + f.url("/signed"); err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
}

// The second server is reached through a Location that holds userinfo, from a URL that holds a query.
func TestDownloadSendsNoCredentialOfARedirect(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t"

	headers := make(chan http.Header, 1)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		serveBody(dlContent)(w, r)
	}))
	t.Cleanup(second.Close)

	f := newFakeAssets(t, map[string]http.HandlerFunc{
		dlChecksumsPath: serveBody(dlChecksums()),
		dlArchivePath:   redirectHandler("/signed?sig=" + secret),
		"/signed":       redirectHandler(strings.Replace(second.URL, "://", "://user:"+secret+"@", 1) + "/asset"),
	})
	cfg := f.config(t, t.TempDir())
	cfg.HTTPClient = &http.Client{}

	a, err := cfg.Download(context.Background(), f.selection())
	if err != nil {
		t.Fatalf("Download() error = %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := <-headers
	for _, name := range []string{"Referer", "Authorization"} {
		if values := got.Values(name); len(values) != 0 {
			t.Errorf("%s = %q, want none", name, values)
		}
	}
	if cfg.HTTPClient.Transport != nil {
		t.Error("Download set Transport on the caller's client")
	}
}

// typedCause is an error of a Transport that a caller finds with errors.As.
type typedCause struct{ text string }

func (e *typedCause) Error() string { return e.text }

func TestDownloadErrorBeforeAResponseKeepsItsCause(t *testing.T) {
	t.Parallel()

	for _, cause := range []error{
		errors.New("Proxy Authentication Required"),
		&typedCause{"Proxy Authentication Required"},
	} {
		f := newFakeRelease(t, nil, nil)
		cfg := f.config(t, t.TempDir())
		cfg.HTTPClient = &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return nil, cause
		})}

		err := downloadError(t, cfg, f.selection())
		if want := `Get "` + f.url(dlChecksumsPath) + `": Proxy Authentication Required`; err.Error() != want {
			t.Errorf("err = %q, want %q", err, want)
		}
		if !errors.Is(err, cause) {
			t.Errorf("errors.Is(%v, the cause) = false, want true", err)
		}
		var typed *typedCause
		if _, want := cause.(*typedCause); errors.As(err, &typed) != want {
			t.Errorf("errors.As(%v) found a *typedCause = %t, want %t", err, !want, want)
		}
	}
}

func TestDownloadBodyErrorKeepsItsCauseUnlessRedirected(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// noRequest has the Transport leave the Request of its response nil.
		noRequest bool
		wantText  string
		wantTyped bool
	}{
		{name: "not redirected", wantText: "reset by the proxy", wantTyped: true},
		{name: "response without its request", noRequest: true, wantText: "the request failed; its cause is withheld because its text can quote a signed URL"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeRelease(t, nil, nil)
			cfg := f.config(t, t.TempDir())
			cfg.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				resp := &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: failingBody{&typedCause{"reset by the proxy"}}, Request: r}
				if tc.noRequest {
					resp.Request = nil
				}

				return resp, nil
			})}

			err := downloadError(t, cfg, f.selection())
			if want := "update: GET " + f.url(dlChecksumsPath) + ": reading checksums: " + tc.wantText; err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
			var typed *typedCause
			if got := errors.As(err, &typed); got != tc.wantTyped {
				t.Errorf("errors.As(%v) found a *typedCause = %t, want %t", err, got, tc.wantTyped)
			}
		})
	}
}

func TestDownloadCutsARefusalThatStartsWithAQuery(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t"

	f := newFakeRelease(t, nil, redirectHandler("/signed?sig="+secret))
	cfg := f.config(t, t.TempDir())
	cfg.HTTPClient.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
		return errors.New("?" + r.URL.RawQuery)
	}

	err := downloadError(t, cfg, f.selection())
	assertNoSecret(t, err, secret)
	if want := "update: GET " + f.url(dlArchivePath) + ": "; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
}

func TestDownloadHonoursErrUseLastResponse(t *testing.T) {
	t.Parallel()

	f := newFakeRelease(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/signed")
		w.WriteHeader(http.StatusFound)
	})
	cfg := f.config(t, t.TempDir())
	cfg.HTTPClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	wantStatus(dlArchivePath, http.StatusFound, "")(t, f, downloadError(t, cfg, f.selection()))
}

func TestDownloadStopsARedirectLoop(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t"

	f := newFakeRelease(t, nil, redirectHandler(dlArchivePath+"?sig="+secret))
	cfg := f.config(t, t.TempDir())

	err := downloadError(t, cfg, f.selection())
	assertNoSecret(t, err, secret)
	if !errors.Is(err, errTooManyRedirects) || !strings.HasSuffix(err.Error(), errTooManyRedirects.Error()) {
		t.Errorf("err = %v, want %v", err, errTooManyRedirects)
	}
	if got := f.count(dlArchivePath); got != maxRedirects {
		t.Errorf("requests = %d, want %d", got, maxRedirects)
	}
	if cfg.HTTPClient.CheckRedirect != nil {
		t.Error("Download set CheckRedirect on the caller's client")
	}
}

func TestDownloadFails(t *testing.T) {
	t.Parallel()

	n := int64(len(dlContent))

	tests := []struct {
		name      string
		checksums http.HandlerFunc
		archive   http.HandlerFunc
		sel       func(*Selection)
		cfg       func(c *Config, dir string)
		// wantArchiveCalls is the number of archive requests expected.
		wantArchiveCalls int
		// wantChecksumsCalls is the number of checksums requests expected.
		wantChecksumsCalls int
		check              func(t *testing.T, f *fakeAssets, err error)
	}{
		{
			name:               "invalid config",
			cfg:                func(c *Config, _ string) { c.MaxDownloadBytes = -1 },
			wantChecksumsCalls: 0,
			check: func(t *testing.T, _ *fakeAssets, err error) {
				var fe *validate.FieldError
				if !errors.Is(err, validate.ErrInvalid) || !errors.As(err, &fe) || fe.Field != "MaxDownloadBytes" {
					t.Errorf("err = %v, want a MaxDownloadBytes FieldError wrapping validate.ErrInvalid", err)
				}
			},
		},
		{
			name: "invalid config before an empty URL",
			cfg:  func(c *Config, _ string) { c.DownloadTimeout = -1 },
			sel:  func(s *Selection) { s.Archive.URL = "" },
			check: func(t *testing.T, _ *fakeAssets, err error) {
				if !errors.Is(err, validate.ErrInvalid) || errors.Is(err, errNoURL) {
					t.Errorf("err = %v, want only the Config error", err)
				}
			},
		},
		{
			name: "empty archive URL",
			sel:  func(s *Selection) { s.Archive.URL = "" },
			check: func(t *testing.T, _ *fakeAssets, err error) {
				if !errors.Is(err, errNoURL) || !strings.Contains(err.Error(), dlArchiveName) {
					t.Errorf("err = %v, want errNoURL naming the archive", err)
				}
			},
		},
		{
			name: "empty checksums URL",
			sel:  func(s *Selection) { s.Checksums.URL = "" },
			check: func(t *testing.T, _ *fakeAssets, err error) {
				if !errors.Is(err, errNoURL) || !strings.Contains(err.Error(), dlChecksumsName) {
					t.Errorf("err = %v, want errNoURL naming the checksums file", err)
				}
			},
		},
		{
			name:               "checksums server error",
			checksums:          respond(http.StatusInternalServerError, "boom"),
			wantChecksumsCalls: 1,
			check:              wantStatus(dlChecksumsPath, http.StatusInternalServerError, "boom"),
		},
		{
			name:               "archive server error",
			archive:            respond(http.StatusInternalServerError, "boom"),
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check:              wantStatus(dlArchivePath, http.StatusInternalServerError, "boom"),
		},
		{
			name:               "archive success status other than 200",
			archive:            respond(http.StatusCreated, dlContent),
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check:              wantStatus(dlArchivePath, http.StatusCreated, dlContent),
		},
		{
			name:               "checksums unlocated 404",
			checksums:          respond(http.StatusNotFound, "Not Found"),
			wantChecksumsCalls: 1,
			check:              wantStatus(dlChecksumsPath, http.StatusNotFound, "Not Found"),
		},
		{
			name:               "archive unlocated 404",
			archive:            respond(http.StatusNotFound, "Not Found"),
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check:              wantStatus(dlArchivePath, http.StatusNotFound, "Not Found"),
		},
		{
			name:               "located server error",
			archive:            respond(http.StatusInternalServerError, "boom"),
			sel:                func(s *Selection) { s.Located = true },
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check:              wantStatus(dlArchivePath, http.StatusInternalServerError, "boom"),
		},
		{
			name:               "missing checksum entry",
			checksums:          serveBody(sha256Hex(dlContent) + "  other.tar.gz\n"),
			wantChecksumsCalls: 1,
			check: func(t *testing.T, _ *fakeAssets, err error) {
				var notFound *ChecksumNotFoundError
				if !errors.As(err, &notFound) || notFound.Name != dlArchiveName {
					t.Fatalf("err = %v, want a *ChecksumNotFoundError for %q", err, dlArchiveName)
				}
				if err.Error() != notFound.Error() {
					t.Errorf("err = %q, want it unwrapped: %q", err, notFound)
				}
			},
		},
		{
			name: "conflicting checksum entries",
			checksums: serveBody(sha256Hex(dlContent) + "  " + dlArchiveName + "\n" +
				sha256Hex("other") + "  " + dlArchiveName + "\n"),
			wantChecksumsCalls: 1,
			check: func(t *testing.T, _ *fakeAssets, err error) {
				var conflict *ChecksumConflictError
				if !errors.As(err, &conflict) || conflict.Name != dlArchiveName {
					t.Fatalf("err = %v, want a *ChecksumConflictError for %q", err, dlArchiveName)
				}
				if err.Error() != conflict.Error() {
					t.Errorf("err = %q, want it unwrapped: %q", err, conflict)
				}
			},
		},
		{
			name:               "checksums over the cap while reading",
			checksums:          serveChunked(dlChecksums(), strings.Repeat("\n", maxChecksumsBytes)),
			wantChecksumsCalls: 1,
			check:              wantSizeLimit(dlChecksumsPath, maxChecksumsBytes),
		},
		{
			// The body is cut short, so only the announced length can fail it with a size error.
			name:               "checksums content length over the cap",
			checksums:          serveTruncated(maxChecksumsBytes+1, dlChecksums()),
			wantChecksumsCalls: 1,
			check:              wantSizeLimit(dlChecksumsPath, maxChecksumsBytes),
		},
		{
			name:               "checksums size hint over the cap",
			checksums:          serveChunked(dlChecksums()),
			sel:                func(s *Selection) { s.Checksums.Size = maxChecksumsBytes + 1 },
			wantChecksumsCalls: 1,
			check:              wantSizeLimit(dlChecksumsPath, maxChecksumsBytes),
		},
		{
			name:               "checksums body cut short",
			checksums:          serveTruncated(1000, sha256Hex(dlContent)),
			wantChecksumsCalls: 1,
			check: func(t *testing.T, f *fakeAssets, err error) {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("err = %v, want io.ErrUnexpectedEOF", err)
				}
				if want := "update: GET " + f.url(dlChecksumsPath) + ": reading checksums: "; !strings.HasPrefix(err.Error(), want) {
					t.Errorf("err = %q, want the prefix %q", err, want)
				}
			},
		},
		{
			// TempDir does not exist, so a size error proves no temporary file was attempted.
			name:               "archive content length over the cap",
			archive:            serveBody(dlContent),
			cfg:                func(c *Config, dir string) { c.MaxDownloadBytes = n - 1; c.TempDir = filepath.Join(dir, "missing") },
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check:              wantSizeLimit(dlArchivePath, n-1),
		},
		{
			name:               "archive size hint over the cap",
			archive:            serveChunked(dlContent),
			sel:                func(s *Selection) { s.Archive.Size = n },
			cfg:                func(c *Config, dir string) { c.MaxDownloadBytes = n - 1; c.TempDir = filepath.Join(dir, "missing") },
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check:              wantSizeLimit(dlArchivePath, n-1),
		},
		{
			name:               "archive over the cap while streaming",
			archive:            serveChunked(dlContent[:5], dlContent[5:]),
			cfg:                func(c *Config, _ string) { c.MaxDownloadBytes = n - 1 },
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check:              wantSizeLimit(dlArchivePath, n-1),
		},
		{
			name:               "archive body cut short",
			archive:            serveTruncated(len(dlContent)+10, dlContent),
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check: func(t *testing.T, f *fakeAssets, err error) {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("err = %v, want io.ErrUnexpectedEOF", err)
				}
				if want := "update: GET " + f.url(dlArchivePath) + ": "; !strings.HasPrefix(err.Error(), want) {
					t.Errorf("err = %q, want the prefix %q", err, want)
				}
			},
		},
		{
			name:               "missing temporary directory",
			cfg:                func(c *Config, dir string) { c.TempDir = filepath.Join(dir, "missing") },
			wantChecksumsCalls: 1,
			wantArchiveCalls:   1,
			check: func(t *testing.T, _ *fakeAssets, err error) {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("err = %v, want os.ErrNotExist", err)
				}
			},
		},
		{
			name: "unparseable URL",
			sel:  func(s *Selection) { s.Checksums.URL = "http://[::1" },
			check: func(t *testing.T, _ *fakeAssets, err error) {
				if err == nil || !strings.HasPrefix(err.Error(), "update: GET http://[::1: ") {
					t.Errorf("err = %v, want a request error naming the URL", err)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeRelease(t, tc.checksums, tc.archive)
			dir := t.TempDir()
			cfg := f.config(t, dir)
			if tc.cfg != nil {
				tc.cfg(&cfg, dir)
			}
			sel := f.selection()
			if tc.sel != nil {
				tc.sel(&sel)
			}

			var calls []progressCall
			a, err := cfg.Download(context.Background(), sel, recordProgress(&calls))
			if err == nil {
				_ = a.Close()
				t.Fatalf("Download() = %v, nil; want an error", a)
			}
			if a != nil {
				t.Errorf("Download() Archive = %v, want nil", a)
			}
			tc.check(t, f, err)
			assertDirEmpty(t, dir)
			if got := f.count(dlChecksumsPath); got != tc.wantChecksumsCalls {
				t.Errorf("checksums requests = %d, want %d", got, tc.wantChecksumsCalls)
			}
			if got := f.count(dlArchivePath); got != tc.wantArchiveCalls {
				t.Errorf("archive requests = %d, want %d", got, tc.wantArchiveCalls)
			}
			assertMonotonic(t, calls)
		})
	}
}

// wantStatus checks for a *StatusError for path with the status and body given.
func wantStatus(path string, status int, body string) func(*testing.T, *fakeAssets, error) {
	return func(t *testing.T, f *fakeAssets, err error) {
		t.Helper()
		var se *StatusError
		if !errors.As(err, &se) {
			t.Fatalf("err = %v, want a *StatusError", err)
		}
		want := StatusError{URL: f.url(path), StatusCode: status, Body: body}
		if *se != want {
			t.Errorf("StatusError = %+v, want %+v", *se, want)
		}
	}
}

// wantSizeLimit checks for a *SizeLimitError for path with the limit given.
func wantSizeLimit(path string, limit int64) func(*testing.T, *fakeAssets, error) {
	return func(t *testing.T, f *fakeAssets, err error) {
		t.Helper()
		var sl *SizeLimitError
		if !errors.As(err, &sl) {
			t.Fatalf("err = %v, want a *SizeLimitError", err)
		}
		if want := (SizeLimitError{URL: f.url(path), Limit: limit}); *sl != want {
			t.Errorf("SizeLimitError = %+v, want %+v", *sl, want)
		}
	}
}

// blockAfter answers 200, sends prefix and then answers nothing more until the request's context
// ends.
func blockAfter(prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, prefix)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
}

// expiringContext is a context with no deadline of its own whose deadline passes when expire is
// called: Done closes and Err is context.DeadlineExceeded, as for a context.WithDeadline whose
// time has come. It lets a test place a caller's deadline at a point of the exchange rather than at
// a wall-clock offset that a slow run can overtake.
type expiringContext struct {
	done chan struct{}
	once sync.Once
}

func newExpiringContext() *expiringContext {
	return &expiringContext{done: make(chan struct{})}
}

// expire makes the deadline pass. Calls after the first do nothing.
func (c *expiringContext) expire() {
	c.once.Do(func() { close(c.done) })
}

// Deadline implements context.Context: the deadline is not a point in time.
func (*expiringContext) Deadline() (time.Time, bool) {
	return time.Time{}, false
}

// Done implements context.Context.
func (c *expiringContext) Done() <-chan struct{} {
	return c.done
}

// Err implements context.Context.
func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// Value implements context.Context. The context carries no values.
func (*expiringContext) Value(any) any {
	return nil
}

func TestDownloadTimeout(t *testing.T) {
	t.Parallel()

	// A stall on the archive is reached only after the checksums request completes, and each
	// request has a deadline of its own, so the archive cases' DownloadTimeout must outlast a fast
	// checksums request under any load. A stalled handler returns as soon as the deadline passes,
	// so the budget costs wall time only, which the parallel cases share.
	const archiveBudget = 2 * time.Second

	tests := []struct {
		name      string
		checksums http.HandlerFunc
		archive   http.HandlerFunc
		timeout   time.Duration
		// callerDeadline has the caller's context expire once the archive handler has sent its
		// first bytes, with DownloadTimeout left at its default.
		callerDeadline bool
		wantPath       string
	}{
		{name: "checksums body", checksums: blockAfter("abc"), timeout: 50 * time.Millisecond, wantPath: dlChecksumsPath},
		{name: "archive body", archive: blockAfter(dlContent[:5]), timeout: archiveBudget, wantPath: dlArchivePath},
		{name: "shorter caller deadline", callerDeadline: true, wantPath: dlArchivePath},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			archive := tc.archive
			if tc.callerDeadline {
				expiring := newExpiringContext()
				t.Cleanup(expiring.expire)
				ctx = expiring
				archive = func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.WriteString(w, dlContent[:5])
					w.(http.Flusher).Flush()
					expiring.expire()
					<-r.Context().Done()
				}
			}

			f := newFakeRelease(t, tc.checksums, archive)
			dir := t.TempDir()
			cfg := f.config(t, dir)
			cfg.DownloadTimeout = tc.timeout

			var calls []progressCall
			a, err := cfg.Download(ctx, f.selection(), recordProgress(&calls))
			if a != nil {
				t.Errorf("Download() Archive = %v, want nil", a)
			}
			var timeoutErr *TimeoutError
			if !errors.As(err, &timeoutErr) {
				t.Fatalf("Download() error = %v, want a *TimeoutError", err)
			}
			if want := f.url(tc.wantPath); timeoutErr.URL != want {
				t.Errorf("TimeoutError.URL = %q, want %q", timeoutErr.URL, want)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("errors.Is(err, context.DeadlineExceeded) = false, want true")
			}
			assertDirEmpty(t, dir)
			for _, c := range calls {
				if c.done != 5 {
					t.Errorf("progress calls %v, want only the bytes before the stall", calls)
				}
			}
		})
	}
}

func TestDownloadTimeoutIsPerRequest(t *testing.T) {
	t.Parallel()

	// The checksums handler takes half the timeout, and the archive handler answers only once the
	// timeout has passed since the checksums request arrived. The two requests together therefore
	// always outlast the timeout, while each leaves about half of it as headroom.
	const timeout = 2 * time.Second

	started := make(chan time.Time, 1)
	checksums := func(w http.ResponseWriter, r *http.Request) {
		started <- time.Now()
		time.Sleep(timeout / 2)
		serveBody(dlChecksums())(w, r)
	}
	archive := func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Until((<-started).Add(timeout + 50*time.Millisecond)))
		serveBody(dlContent)(w, r)
	}
	f := newFakeRelease(t, checksums, archive)
	dir := t.TempDir()
	cfg := f.config(t, dir)
	cfg.DownloadTimeout = timeout

	a, err := cfg.Download(context.Background(), f.selection())
	if err != nil {
		t.Fatalf("Download() error = %v, want the two requests bounded separately", err)
	}
	assertVerifiedArchive(t, a, dir)
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestDownloadCancellationDuringTheArchiveBody(t *testing.T) {
	t.Parallel()

	arrived := make(chan struct{})
	f := newFakeRelease(t, nil, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, dlContent[:5])
		w.(http.Flusher).Flush()
		close(arrived)
		<-r.Context().Done()
	})
	dir := t.TempDir()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-arrived
		cancel()
	}()

	a, err := f.config(t, dir).Download(ctx, f.selection())
	if a != nil {
		t.Errorf("Download() Archive = %v, want nil", a)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Download() error = %v, want context.Canceled", err)
	}
	var timeoutErr *TimeoutError
	if errors.As(err, &timeoutErr) {
		t.Errorf("Download() error = %v, want no *TimeoutError", err)
	}
	assertDirEmpty(t, dir)
}

func TestDownloadProgress(t *testing.T) {
	t.Parallel()

	n := int64(len(dlContent))

	tests := []struct {
		name    string
		archive http.HandlerFunc
		size    int64
		// wantTotal is the total of every call before the final one.
		wantTotal int64
	}{
		{name: "content length", archive: serveChunkedWithLength(dlContent[:5], dlContent[5:]), wantTotal: n},
		{name: "content length over a size hint", archive: serveChunkedWithLength(dlContent[:5], dlContent[5:]), size: 1000, wantTotal: n},
		{name: "size hint", archive: serveChunked(dlContent[:5], dlContent[5:]), size: n, wantTotal: n},
		{name: "wrong size hint", archive: serveChunked(dlContent[:5], dlContent[5:]), size: 1000, wantTotal: 1000},
		{name: "unknown", archive: serveChunked(dlContent[:5], dlContent[5:]), wantTotal: -1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeRelease(t, nil, tc.archive)
			sel := f.selection()
			sel.Archive.Size = tc.size

			var calls []progressCall
			a, err := f.config(t, t.TempDir()).Download(context.Background(), sel, recordProgress(&calls))
			if err != nil {
				t.Fatalf("Download() error = %v", err)
			}
			if err := a.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			if len(calls) < 2 {
				t.Fatalf("progress calls %v, want a streaming call and a final call", calls)
			}
			assertMonotonic(t, calls)
			last := calls[len(calls)-1]
			if last != (progressCall{n, n}) {
				t.Errorf("final progress call = %v, want {%d %d}", last, n, n)
			}
			for _, c := range calls[:len(calls)-1] {
				if c.total != tc.wantTotal {
					t.Errorf("progress calls %v, want total %d before the final call", calls, tc.wantTotal)
					break
				}
			}
			if calls[len(calls)-2].done != n {
				t.Errorf("progress calls %v, want the last streaming call to report every byte", calls)
			}
		})
	}
}

func TestDownloadProgressStopsAtFailure(t *testing.T) {
	t.Parallel()

	wrong := strings.Repeat("x", len(dlContent))

	tests := []struct {
		name    string
		archive http.HandlerFunc
	}{
		{name: "unknown total", archive: serveChunked(wrong[:5], wrong[5:])},
		{name: "content length", archive: serveChunkedWithLength(wrong[:5], wrong[5:])},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeRelease(t, nil, tc.archive)

			var calls []progressCall
			_, err := f.config(t, t.TempDir()).Download(context.Background(), f.selection(), recordProgress(&calls))
			var mismatch *ChecksumMismatchError
			if !errors.As(err, &mismatch) {
				t.Fatalf("Download() error = %v, want a *ChecksumMismatchError", err)
			}
			if len(calls) == 0 {
				t.Fatalf("no progress calls, want the streamed bytes reported")
			}
			for i := 1; i < len(calls); i++ {
				if calls[i].done <= calls[i-1].done {
					t.Errorf("progress calls %v: a call repeats the count, as the final call would", calls)
				}
			}
			for _, c := range calls {
				if c.total == c.done && c.total != int64(len(wrong)) {
					t.Errorf("progress calls %v: a final call after a failure", calls)
				}
			}
			if last := calls[len(calls)-1]; last.done != int64(len(wrong)) {
				t.Errorf("last progress call = %v, want every streamed byte", last)
			}
		})
	}
}

func TestDownloadLastProgressOptionWins(t *testing.T) {
	t.Parallel()

	k := newKitRelease(t, t.TempDir())

	var first, second []progressCall
	_, a, err := k.update(context.Background(), recordProgress(&first), recordProgress(&second))
	if err != nil {
		t.Fatalf("Download() error = %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(first) != 0 || len(second) == 0 {
		t.Errorf("progress calls = %v and %v, want only the last option's callback called", first, second)
	}
}

func TestDownloadEmptyArchiveWithContentLengthZero(t *testing.T) {
	t.Parallel()

	f := newFakeRelease(t, serveBody(sha256Hex("")+"  "+dlArchiveName+"\n"), serveBody(""))
	dir := t.TempDir()
	cfg := f.config(t, dir)
	cfg.MaxDownloadBytes = 10
	sel := f.selection()
	sel.Archive.Size = 11

	var calls []progressCall
	a, err := cfg.Download(context.Background(), sel, recordProgress(&calls))
	if err != nil {
		t.Fatalf("Download() error = %v, want a Content-Length of 0 to override the size hint", err)
	}
	if a.Size() != 0 {
		t.Errorf("Size = %d, want 0", a.Size())
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertDirEmpty(t, dir)
	if want := []progressCall{{0, 0}}; len(calls) != 1 || calls[0] != want[0] {
		t.Errorf("progress calls = %v, want %v", calls, want)
	}
}

// kitMode is one way the updatetest server publishes its release to a GitHubSource.
type kitMode struct {
	name string
	// opts selects the mode on the server.
	opts []updatetest.Option
	// listed reports that the source reads the release's asset list from the REST API; otherwise
	// it takes the release from the redirect, and Select locates the assets.
	listed bool
}

// kitModes returns both serving modes: the release by the redirect, and by the REST API.
func kitModes() []kitMode {
	return []kitMode{
		{name: "redirect"},
		{name: "API", opts: []updatetest.Option{updatetest.APIOnly()}, listed: true},
	}
}

// kitRelease is a release dlTag of testOwner/testRepo for the platform the test runs on, the
// updatetest server publishing it, and a Config that finds it through a GitHubSource and downloads
// it.
type kitRelease struct {
	rel updatetest.Release
	srv *updatetest.Server
	cfg Config
}

// newKitRelease starts an updatetest server with opts and returns it with a valid Config whose
// temporary files go to dir and whose requests, the source's included, go to the server. The
// release's binary is the Config's Name, so Select names the archive the server publishes.
func newKitRelease(t *testing.T, dir string, opts ...updatetest.Option) kitRelease {
	t.Helper()

	cfg := validConfig(t.TempDir())
	rel := updatetest.NewRelease(t, testOwner, testRepo, dlTag, cfg.Name)
	srv := updatetest.NewServer(t, rel, opts...)
	cfg.TrustedKeys = []string{srv.PublicKey()}
	cfg.TempDir = dir
	cfg.HTTPClient = srv.Client()
	cfg.Source = kitSource(srv)

	return kitRelease{rel: rel, srv: srv, cfg: cfg}
}

// update finds the latest release, selects its assets and downloads them, and returns the
// Selection, the Archive and the error of the first step that fails.
func (k kitRelease) update(ctx context.Context, opts ...DownloadOption) (Selection, *Archive, error) {
	rel, err := k.cfg.Source.Latest(ctx, Stable)
	if err != nil {
		return Selection{}, nil, err
	}
	sel, err := k.cfg.Select(rel)
	if err != nil {
		return Selection{}, nil, err
	}
	a, err := k.cfg.Download(ctx, sel, opts...)
	return sel, a, err
}

// assertRequests fails when the server's checksums file or archive has not received the number
// of requests given.
func (k kitRelease) assertRequests(t *testing.T, checksums, archive int) {
	t.Helper()

	if got := k.srv.Requests(updatetest.TargetChecksums); got != checksums {
		t.Errorf("checksums requests = %d, want %d", got, checksums)
	}
	if got := k.srv.Requests(updatetest.TargetArchive); got != archive {
		t.Errorf("archive requests = %d, want %d", got, archive)
	}
}

func TestDownloadTheReleaseTheSourceFinds(t *testing.T) {
	t.Parallel()

	for _, m := range kitModes() {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			k := newKitRelease(t, dir, m.opts...)

			var calls []progressCall
			sel, a, err := k.update(context.Background(), recordProgress(&calls))
			if err != nil {
				t.Fatalf("update error = %v", err)
			}
			if sel.Located == m.listed {
				t.Errorf("Selection.Located = %v, want %v", sel.Located, !m.listed)
			}
			if got := filepath.Dir(a.Name()); got != dir {
				t.Errorf("Name dir = %q, want %q", got, dir)
			}
			got, err := io.ReadAll(a)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if string(got) != string(k.rel.Archive) {
				t.Errorf("content = %d bytes, want the %d bytes of the release archive", len(got), len(k.rel.Archive))
			}
			n := int64(len(k.rel.Archive))
			if len(calls) == 0 || calls[len(calls)-1] != (progressCall{n, n}) {
				t.Errorf("progress calls %v, want a final call {%d %d}", calls, n, n)
			}
			if err := a.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			assertDirEmpty(t, dir)
			k.assertRequests(t, 1, 1)
		})
	}
}

func TestDownloadMissingAsset(t *testing.T) {
	t.Parallel()

	for _, m := range kitModes() {
		for _, missing := range []string{"archive", "checksums"} {
			t.Run(m.name+" "+missing, func(t *testing.T) {
				t.Parallel()

				dir := t.TempDir()
				name := updatetest.DefaultChecksumsName
				if missing == "archive" {
					name = updatetest.ArchiveName(validIdentity().Name, runtime.GOOS, runtime.GOARCH, asset.DefaultExtFor(runtime.GOOS))
				}
				k := newKitRelease(t, dir, append([]updatetest.Option{updatetest.MissingAsset(name)}, m.opts...)...)

				_, a, err := k.update(context.Background())
				if a != nil {
					_ = a.Close()
					t.Fatalf("update Archive = %v, want nil", a)
				}
				var nf *AssetNotFoundError
				if !errors.As(err, &nf) {
					t.Fatalf("update error = %v, want a *AssetNotFoundError", err)
				}
				if want := (AssetNotFoundError{Tag: dlTag, Name: name}); *nf != want {
					t.Errorf("AssetNotFoundError = %+v, want %+v", *nf, want)
				}
				assertDirEmpty(t, dir)

				// A listed release is rejected by Select before any download; a located one fails at
				// the asset's 404, and a missing checksums file before the archive is requested.
				switch {
				case m.listed:
					k.assertRequests(t, 0, 0)
				case missing == "archive":
					k.assertRequests(t, 1, 1)
				default:
					k.assertRequests(t, 1, 0)
				}
			})
		}
	}
}

func TestDownloadBadChecksum(t *testing.T) {
	t.Parallel()

	for _, m := range kitModes() {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			k := newKitRelease(t, dir, append([]updatetest.Option{updatetest.BadChecksum()}, m.opts...)...)

			var calls []progressCall
			_, a, err := k.update(context.Background(), recordProgress(&calls))
			if a != nil {
				_ = a.Close()
				t.Fatalf("update Archive = %v, want nil", a)
			}
			var mismatch *ChecksumMismatchError
			if !errors.As(err, &mismatch) {
				t.Fatalf("update error = %v, want a *ChecksumMismatchError", err)
			}
			listed := strings.Fields(string(k.srv.ChecksumsFile()))[0]
			want := ChecksumMismatchError{Name: k.rel.ArchiveName, Want: listed, Got: updatetest.Digest(k.rel.Archive)}
			if *mismatch != want {
				t.Errorf("ChecksumMismatchError = %+v, want %+v", *mismatch, want)
			}
			if want.Want == want.Got {
				t.Errorf("checksums file lists %s, the archive's own digest", listed)
			}
			assertDirEmpty(t, dir)
			// The last streaming call already reports every byte against the Content-Length, so a
			// final call after the failure would repeat it.
			for i := 1; i < len(calls); i++ {
				if calls[i].done <= calls[i-1].done {
					t.Errorf("progress calls %v: a call repeats the count, as the final call would", calls)
				}
			}
			k.assertRequests(t, 1, 1)
		})
	}
}

func TestDownloadTimeoutWaitingForHeaders(t *testing.T) {
	t.Parallel()

	// The archive stall is reached only after the checksums request completes, and each request
	// has a deadline of its own, so archiveBudget must outlast a fast checksums request under any
	// load. A stalled request ends as soon as the deadline passes, so the budget costs wall time
	// only, which the parallel cases share.
	const archiveBudget = 2 * time.Second

	tests := []struct {
		name    string
		target  updatetest.Target
		timeout time.Duration
		// callerDeadline has the caller's context expire once the stalled request is waiting, with
		// DownloadTimeout left at its default.
		callerDeadline bool
		wantArchive    int
	}{
		{name: "checksums", target: updatetest.TargetChecksums, timeout: 50 * time.Millisecond},
		{name: "archive", target: updatetest.TargetArchive, timeout: archiveBudget, wantArchive: 1},
		{name: "shorter caller deadline on the checksums", target: updatetest.TargetChecksums, callerDeadline: true},
		{name: "shorter caller deadline on the archive", target: updatetest.TargetArchive, callerDeadline: true, wantArchive: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			k := newKitRelease(t, dir, updatetest.Slow(tc.target, make(chan struct{})))
			k.cfg.DownloadTimeout = tc.timeout

			ctx := context.Background()
			if tc.callerDeadline {
				expiring := newExpiringContext()
				t.Cleanup(expiring.expire)
				ctx = expiring
				go func() {
					select {
					case <-k.srv.Blocked(tc.target):
						expiring.expire()
					case <-expiring.Done():
					}
				}()
			}

			var calls []progressCall
			sel, a, err := k.update(ctx, recordProgress(&calls))
			if a != nil {
				_ = a.Close()
				t.Fatalf("update Archive = %v, want nil", a)
			}
			var timeoutErr *TimeoutError
			if !errors.As(err, &timeoutErr) {
				t.Fatalf("update error = %v, want a *TimeoutError", err)
			}
			wantURL := sel.Checksums.URL
			if tc.target == updatetest.TargetArchive {
				wantURL = sel.Archive.URL
			}
			if timeoutErr.URL != wantURL {
				t.Errorf("TimeoutError.URL = %q, want %q", timeoutErr.URL, wantURL)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("errors.Is(err, context.DeadlineExceeded) = false, want true")
			}
			if len(calls) != 0 {
				t.Errorf("progress calls %v, want none before the headers", calls)
			}
			assertDirEmpty(t, dir)
			k.assertRequests(t, 1, tc.wantArchive)
		})
	}
}

func TestDownloadCancellationWaitingForHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		target      updatetest.Target
		wantArchive int
	}{
		{name: "checksums", target: updatetest.TargetChecksums},
		{name: "archive", target: updatetest.TargetArchive, wantArchive: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			k := newKitRelease(t, dir, updatetest.Slow(tc.target, make(chan struct{})))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				select {
				case <-k.srv.Blocked(tc.target):
					cancel()
				case <-ctx.Done():
				}
			}()

			_, a, err := k.update(ctx)
			if a != nil {
				_ = a.Close()
				t.Fatalf("update Archive = %v, want nil", a)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("update error = %v, want context.Canceled", err)
			}
			var timeoutErr *TimeoutError
			if errors.As(err, &timeoutErr) {
				t.Errorf("update error = %v, want no *TimeoutError", err)
			}
			assertDirEmpty(t, dir)
			k.assertRequests(t, 1, tc.wantArchive)
		})
	}
}

// installAll runs the whole update a consumer runs: it finds the latest release, selects and
// downloads its assets, extracts the binary beside the Config's executable and installs it. It
// returns the error of the first step that fails, having released whatever that step left.
func (k kitRelease) installAll(ctx context.Context) error {
	_, a, err := k.update(ctx)
	if err != nil {
		return err
	}
	target, err := k.cfg.Target()
	if err != nil {
		_ = a.Close()
		return err
	}
	staged, err := k.cfg.Extract(ctx, a, filepath.Dir(target))
	if err != nil {
		return err
	}
	installed, err := k.cfg.Install(staged)
	if err != nil {
		return err
	}
	return installed.Discard()
}

// assertSignatureRequests fails when the server's signature has not received n requests.
func (k kitRelease) assertSignatureRequests(t *testing.T, n int) {
	t.Helper()

	if got := k.srv.Requests(updatetest.TargetSignature); got != n {
		t.Errorf("signature requests = %d, want %d", got, n)
	}
}

// listDir returns the names of the entries of dir.
func listDir(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// withExecutable points k's Config at a new executable holding body in a directory of its own and
// returns its path.
func (k *kitRelease) withExecutable(t *testing.T, body string) string {
	t.Helper()

	exe := filepath.Join(t.TempDir(), k.cfg.Name)
	if err := os.WriteFile(exe, []byte(body), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	k.cfg.Executable = func() (string, error) { return exe, nil }
	return exe
}

func TestUpdateRefusesAnUnauthenticatedRelease(t *testing.T) {
	t.Parallel()

	sigName := updatetest.DefaultChecksumsName + signatureSuffix

	tests := []struct {
		name  string
		fault updatetest.Option
		check func(t *testing.T, err error)
		// missing reports that the signature asset is absent, so a listed release fails at Select
		// and requests neither the checksums file nor the signature.
		missing bool
	}{
		{
			name:  "tampered",
			fault: updatetest.Tampered(),
			check: func(t *testing.T, err error) {
				var mismatch *SignatureMismatchError
				if !errors.As(err, &mismatch) || mismatch.Name != sigName || mismatch.KeyID == "" {
					t.Errorf("err = %v, want a *SignatureMismatchError for %q naming the key", err, sigName)
				}
			},
		},
		{
			name:  "bad signature",
			fault: updatetest.BadSignature(),
			check: func(t *testing.T, err error) {
				var mismatch *SignatureMismatchError
				if !errors.As(err, &mismatch) || mismatch.Name != sigName || mismatch.KeyID == "" {
					t.Errorf("err = %v, want a *SignatureMismatchError for %q naming the key", err, sigName)
				}
			},
		},
		{
			name:  "unknown key",
			fault: updatetest.UnknownKey(),
			check: func(t *testing.T, err error) {
				var unknown *UnknownKeyError
				if !errors.As(err, &unknown) || unknown.Name != sigName || len(unknown.KeyID) != 16 {
					t.Errorf("err = %v, want an *UnknownKeyError for %q with a 16-digit key id", err, sigName)
				}
			},
		},
		{
			name:    "missing signature",
			fault:   updatetest.MissingAsset(sigName),
			missing: true,
			check: func(t *testing.T, err error) {
				var nf *AssetNotFoundError
				if !errors.As(err, &nf) || *nf != (AssetNotFoundError{Tag: dlTag, Name: sigName}) {
					t.Errorf("err = %v, want a *AssetNotFoundError for %q", err, sigName)
				}
			},
		},
	}

	for _, m := range kitModes() {
		for _, tc := range tests {
			t.Run(m.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				tmp := t.TempDir()
				k := newKitRelease(t, tmp, append([]updatetest.Option{tc.fault}, m.opts...)...)
				const oldBody = "#!/bin/sh\necho v1.0.0\n"
				exe := k.withExecutable(t, oldBody)
				before := listDir(t, filepath.Dir(exe))

				err := k.installAll(context.Background())
				if err == nil {
					t.Fatal("update error = nil, want the release refused")
				}
				tc.check(t, err)

				if got, err := os.ReadFile(exe); err != nil || string(got) != oldBody {
					t.Errorf("executable = %q, %v; want it unchanged", got, err)
				}
				if _, err := os.Lstat(exe + ".old"); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("Lstat(%s.old) error = %v, want no backup", exe, err)
				}
				if after := listDir(t, filepath.Dir(exe)); strings.Join(after, "\n") != strings.Join(before, "\n") {
					t.Errorf("executable directory holds %q, want %q", after, before)
				}
				assertDirEmpty(t, tmp)

				switch {
				case tc.missing && m.listed:
					k.assertRequests(t, 0, 0)
					k.assertSignatureRequests(t, 0)
				default:
					k.assertRequests(t, 1, 0)
					k.assertSignatureRequests(t, 1)
				}
			})
		}
	}
}

func TestUpdateInstallsASignedRelease(t *testing.T) {
	t.Parallel()

	for _, m := range kitModes() {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()

			tmp := t.TempDir()
			k := newKitRelease(t, tmp, m.opts...)
			exe := k.withExecutable(t, "#!/bin/sh\necho v1.0.0\n")

			if err := k.installAll(context.Background()); err != nil {
				t.Fatalf("update error = %v", err)
			}
			if got, err := os.ReadFile(exe); err != nil || string(got) != string(updatetest.ReleaseExecutable(t, dlTag)) {
				t.Errorf("executable = %.64q, %v; want the release's binary", got, err)
			}
			assertDirEmpty(t, tmp)
			k.assertRequests(t, 1, 1)
			k.assertSignatureRequests(t, 1)
		})
	}
}

func TestDownloadAllowUnsignedFetchesNoSignature(t *testing.T) {
	t.Parallel()

	for _, m := range kitModes() {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			// The signature the server serves does not verify, so a request for it that was
			// checked would fail the download.
			k := newKitRelease(t, dir, append([]updatetest.Option{updatetest.BadSignature()}, m.opts...)...)
			k.cfg.TrustedKeys = nil
			k.cfg.AllowUnsigned = true

			sel, a, err := k.update(context.Background())
			if err != nil {
				t.Fatalf("update error = %v", err)
			}
			if sel.Signature != (Asset{}) {
				t.Errorf("Selection.Signature = %+v, want the zero Asset", sel.Signature)
			}
			if err := a.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			assertDirEmpty(t, dir)
			k.assertRequests(t, 1, 1)
			k.assertSignatureRequests(t, 0)
		})
	}
}

const dlSignaturePath = dlChecksumsPath + signatureSuffix

// newSignedFakeRelease starts a fakeAssets serving the archive, the checksums file and, at
// dlSignaturePath, sig, and returns it with a Config trusting key. A nil sig serves key's
// signature over the checksums file.
func newSignedFakeRelease(t *testing.T, key *minisigntest.Key, sig http.HandlerFunc) (*fakeAssets, Config, string) {
	t.Helper()

	if sig == nil {
		sig = serveBody(string(key.Sign([]byte(dlChecksums()), "file:"+dlChecksumsName)))
	}
	f := newFakeAssets(t, map[string]http.HandlerFunc{
		dlChecksumsPath: serveBody(dlChecksums()),
		dlArchivePath:   serveBody(dlContent),
		dlSignaturePath: sig,
	})
	dir := t.TempDir()
	cfg := validConfig(t.TempDir())
	cfg.TrustedKeys = []string{key.PublicKey()}
	cfg.TempDir = dir
	cfg.HTTPClient = f.server.Client()
	return f, cfg, dir
}

// signedSelection is f's Selection with the signature at dlSignaturePath.
func signedSelection(f *fakeAssets) Selection {
	sel := f.selection()
	sel.Signature = Asset{Name: dlChecksumsName + signatureSuffix, URL: f.url(dlSignaturePath)}
	return sel
}

func TestDownloadVerifiesTheSignature(t *testing.T) {
	t.Parallel()

	key, err := minisigntest.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f, cfg, dir := newSignedFakeRelease(t, key, nil)

	a, err := cfg.Download(context.Background(), signedSelection(f))
	if err != nil {
		t.Fatalf("Download() error = %v", err)
	}
	assertVerifiedArchive(t, a, dir)
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, p := range []string{dlChecksumsPath, dlSignaturePath, dlArchivePath} {
		if got := f.count(p); got != 1 {
			t.Errorf("requests to %s = %d, want 1", p, got)
		}
	}
}

func TestDownloadSignatureFails(t *testing.T) {
	t.Parallel()

	sigName := dlChecksumsName + signatureSuffix

	tests := []struct {
		name string
		sig  http.HandlerFunc
		sel  func(*Selection)
		// wantChecksumsCalls and wantSignatureCalls are the requests expected; the archive is
		// never requested.
		wantChecksumsCalls int
		wantSignatureCalls int
		check              func(t *testing.T, f *fakeAssets, err error)
	}{
		{
			name: "no signature in the selection",
			sel:  func(s *Selection) { s.Signature = Asset{} },
			check: func(t *testing.T, _ *fakeAssets, err error) {
				if !errors.Is(err, errNoURL) || !strings.Contains(err.Error(), strconv.Quote(sigName)) {
					t.Errorf("err = %v, want errNoURL naming %q", err, sigName)
				}
			},
		},
		{
			name:               "malformed",
			sig:                serveBody("untrusted comment: x\nnot a signature\n"),
			wantChecksumsCalls: 1,
			wantSignatureCalls: 1,
			check: func(t *testing.T, _ *fakeAssets, err error) {
				var malformed *SignatureMalformedError
				if !errors.As(err, &malformed) || malformed.Name != sigName {
					t.Fatalf("err = %v, want a *SignatureMalformedError for %q", err, sigName)
				}
				if malformed.Err == nil || !strings.Contains(err.Error(), "2 lines, want 4") {
					t.Errorf("err = %v, want it to say what does not parse", err)
				}
			},
		},
		{
			name:               "unlocated 404",
			sig:                respond(http.StatusNotFound, "Not Found"),
			wantChecksumsCalls: 1,
			wantSignatureCalls: 1,
			check:              wantStatus(dlSignaturePath, http.StatusNotFound, "Not Found"),
		},
		{
			name:               "located 404",
			sig:                respond(http.StatusNotFound, "Not Found"),
			sel:                func(s *Selection) { s.Located = true },
			wantChecksumsCalls: 1,
			wantSignatureCalls: 1,
			check: func(t *testing.T, _ *fakeAssets, err error) {
				var nf *AssetNotFoundError
				if !errors.As(err, &nf) || *nf != (AssetNotFoundError{Tag: dlTag, Name: sigName}) {
					t.Errorf("err = %v, want a *AssetNotFoundError for %q", err, sigName)
				}
			},
		},
		{
			name:               "content length over the cap",
			sig:                serveBody(strings.Repeat("x", maxSignatureBytes+1)),
			wantChecksumsCalls: 1,
			wantSignatureCalls: 1,
			check:              wantSizeLimit(dlSignaturePath, maxSignatureBytes),
		},
		{
			name:               "over the cap while reading",
			sig:                serveChunked(strings.Repeat("x", maxSignatureBytes), "x"),
			wantChecksumsCalls: 1,
			wantSignatureCalls: 1,
			check:              wantSizeLimit(dlSignaturePath, maxSignatureBytes),
		},
		{
			name:               "body cut short",
			sig:                serveTruncated(1000, "untrusted comment: x\n"),
			wantChecksumsCalls: 1,
			wantSignatureCalls: 1,
			check: func(t *testing.T, f *fakeAssets, err error) {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("err = %v, want io.ErrUnexpectedEOF", err)
				}
				if want := "update: GET " + f.url(dlSignaturePath) + ": reading signature: "; !strings.HasPrefix(err.Error(), want) {
					t.Errorf("err = %q, want the prefix %q", err, want)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			key, err := minisigntest.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatalf("GenerateKey: %v", err)
			}
			f, cfg, dir := newSignedFakeRelease(t, key, tc.sig)
			sel := signedSelection(f)
			if tc.sel != nil {
				tc.sel(&sel)
			}

			a, err := cfg.Download(context.Background(), sel)
			if a != nil {
				_ = a.Close()
				t.Fatalf("Download() Archive = %v, want nil", a)
			}
			tc.check(t, f, err)
			assertDirEmpty(t, dir)
			if got := f.count(dlChecksumsPath); got != tc.wantChecksumsCalls {
				t.Errorf("checksums requests = %d, want %d", got, tc.wantChecksumsCalls)
			}
			if got := f.count(dlSignaturePath); got != tc.wantSignatureCalls {
				t.Errorf("signature requests = %d, want %d", got, tc.wantSignatureCalls)
			}
			if got := f.count(dlArchivePath); got != 0 {
				t.Errorf("archive requests = %d, want 0", got)
			}
		})
	}
}

func TestSignatureError(t *testing.T) {
	t.Parallel()

	cause := errors.New("odd")
	err := signatureError("checksums.txt.minisig", cause)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), `"checksums.txt.minisig"`) {
		t.Errorf("signatureError() = %v, want the cause wrapped with the asset's name", err)
	}
	if err := signatureError("checksums.txt.minisig", nil); err != nil {
		t.Errorf("signatureError(nil) = %v, want nil", err)
	}
}

func TestDownloadRateLimitedStatusStaysAStatusError(t *testing.T) {
	t.Parallel()

	f := newFakeRelease(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}, nil)
	dir := t.TempDir()

	_, err := f.config(t, dir).Download(context.Background(), f.selection())

	var se *StatusError
	if !errors.As(err, &se) || se.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("err = %v, want a *StatusError with status 429", err)
	}
	var rl *RateLimitError
	if errors.As(err, &rl) {
		t.Errorf("err = %v, want no *RateLimitError", err)
	}
}
