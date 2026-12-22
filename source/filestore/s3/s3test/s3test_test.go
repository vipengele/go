package s3test_test

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/filestore/s3/internal/sigv4"
	"go.vipengele.org/filestore/s3/s3test"
)

type request struct {
	method, path string
	query        url.Values
	header       http.Header
	body         []byte
	// hash, when set, is signed in place of the body's.
	hash   string
	secret string
	token  string
	at     time.Time
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func do(t *testing.T, client *http.Client, s *s3test.Server, r request) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), r.method, s.URL(), bytes.NewReader(r.body))
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Path, req.URL.RawQuery = r.path, r.query.Encode()
	for name, values := range r.header {
		req.Header[name] = values
	}
	if client == nil {
		client = http.DefaultClient
	} else {
		req.URL.Host = s3test.Bucket + "." + req.URL.Host
		req.Host = req.URL.Host
	}
	creds := sigv4.Credentials{AccessKeyID: s3test.AccessKeyID, SecretAccessKey: s3test.SecretAccessKey, SessionToken: r.token}
	if r.secret != "" {
		creds.SecretAccessKey = r.secret
	}
	if r.hash == "" {
		r.hash = sigv4.PayloadHash(r.body)
	}
	if r.at.IsZero() {
		r.at = time.Now()
	}
	if err := sigv4.Sign(req, creds, s3test.Region, r.hash, r.at); err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{status: res.StatusCode, header: res.Header, body: body}
}

// wantError checks that res is an error document and nothing else: a handler that goes on after a
// refusal appends its own answer to it.
func wantError(t *testing.T, res response, status int, code string) {
	t.Helper()
	var e struct {
		XMLName xml.Name `xml:"Error"`
		Code    string
	}
	document := xml.NewDecoder(bytes.NewReader(res.body))
	if err := document.Decode(&e); err != nil {
		t.Fatalf("status %d, body %q: %v", res.status, res.body, err)
	}
	if _, err := document.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("body %q goes on after the error", res.body)
	}
	if got := res.header.Get("Content-Type"); got != "application/xml" {
		t.Fatalf("Content-Type = %q, want application/xml", got)
	}
	if res.status != status || e.Code != code {
		t.Fatalf("got %d %s, want %d %s", res.status, e.Code, status, code)
	}
}

func TestObjects(t *testing.T) {
	s := s3test.Start(t)
	const key = "a b//./../é+&"
	path := "/" + s3test.Bucket + "/" + key

	put := do(t, nil, s, request{method: http.MethodPut, path: path, body: []byte("one")})
	if put.status != http.StatusOK {
		t.Fatalf("put: %d %s", put.status, put.body)
	}
	got := do(t, nil, s, request{method: http.MethodGet, path: path})
	etag := got.header.Get("ETag")
	if got.status != http.StatusOK || string(got.body) != "one" || etag == "" {
		t.Fatalf("get: %d %q etag %q", got.status, got.body, etag)
	}
	if put.header.Get("ETag") != etag {
		t.Fatalf("put: etag %q, want %q", put.header.Get("ETag"), etag)
	}
	conditional := request{method: http.MethodGet, path: path, header: http.Header{"If-None-Match": {etag}}}
	if res := do(t, nil, s, conditional); res.status != http.StatusNotModified {
		t.Fatalf("conditional get: %d", res.status)
	}
	s.Put(key, []byte("two"))
	if res := do(t, nil, s, conditional); res.status != http.StatusOK || string(res.body) != "two" {
		t.Fatalf("conditional get after put: %d %q", res.status, res.body)
	}
	if res := do(t, nil, s, request{method: http.MethodDelete, path: path}); res.status != http.StatusNoContent {
		t.Fatalf("delete: %d", res.status)
	}
	wantError(t, do(t, nil, s, request{method: http.MethodGet, path: path}), http.StatusNotFound, "NoSuchKey")
	s.Put("k", nil)
	s.Delete("k")
	wantError(t, do(t, nil, s, request{method: http.MethodGet, path: "/" + s3test.Bucket + "/k"}), http.StatusNotFound, "NoSuchKey")
}

func TestGetHeaders(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := s3test.Start(t, s3test.WithClock(clocktest.New(now)))
	// Left to itself, net/http takes text for text/plain and sends a long body without its length.
	s.Put("k", bytes.Repeat([]byte("a"), 64<<10))

	res := do(t, nil, s, request{method: http.MethodGet, path: "/" + s3test.Bucket + "/k", at: now})
	for name, want := range map[string]string{
		"Content-Type":   "application/octet-stream",
		"Content-Length": "65536",
		"Last-Modified":  "Fri, 02 Jan 2026 03:04:05 GMT",
	} {
		if got := res.header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// recordingTB records what Start asks of the test it runs for.
type recordingTB struct {
	testing.TB
	helper   bool
	cleanups []func()
}

func (r *recordingTB) Helper() { r.helper = true }

func (r *recordingTB) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }

func TestStartRunsUntilTheCleanup(t *testing.T) {
	tb := &recordingTB{TB: t}
	s := s3test.Start(tb)
	if !tb.helper {
		t.Error("Start is not marked as a test helper")
	}
	if res := do(t, nil, s, request{method: http.MethodGet, path: "/" + s3test.Bucket + "/k"}); res.status != http.StatusNotFound {
		t.Errorf("before the cleanup: status %d, want 404", res.status)
	}

	for _, cleanup := range tb.cleanups {
		cleanup()
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(s.URL(), "http://"))
	if err == nil {
		_ = conn.Close()
		t.Error("the server still listens after the cleanup")
	}
}

func TestBuckets(t *testing.T) {
	s := s3test.Start(t)
	create := request{method: http.MethodPut, path: "/other"}
	wantError(t, do(t, nil, s, request{method: http.MethodGet, path: "/other/k"}), http.StatusNotFound, "NoSuchBucket")
	if res := do(t, nil, s, create); res.status != http.StatusOK {
		t.Fatalf("create: %d %s", res.status, res.body)
	}
	wantError(t, do(t, nil, s, create), http.StatusConflict, "BucketAlreadyOwnedByYou")
	wantError(t, do(t, nil, s, request{method: http.MethodGet, path: "/other"}), http.StatusNotImplemented, "NotImplemented")
}

func TestVirtualHostStyle(t *testing.T) {
	s := s3test.Start(t)
	s.Put("dir/k", []byte("one"))
	u, err := url.Parse(s.URL())
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, u.Host)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	res := do(t, &http.Client{Transport: transport}, s, request{method: http.MethodGet, path: "/dir/k"})
	if res.status != http.StatusOK || string(res.body) != "one" {
		t.Fatalf("get: %d %s", res.status, res.body)
	}
}

type listing struct {
	KeyCount              int
	IsTruncated           bool
	NextContinuationToken string
	Contents              []struct{ Key, ETag string }
}

func list(t *testing.T, s *s3test.Server, query url.Values) listing {
	t.Helper()
	query.Set("list-type", "2")
	res := do(t, nil, s, request{method: http.MethodGet, path: "/" + s3test.Bucket, query: query})
	var l listing
	if err := xml.Unmarshal(res.body, &l); err != nil || res.status != http.StatusOK {
		t.Fatalf("list: %d %q: %v", res.status, res.body, err)
	}
	return l
}

func TestListPages(t *testing.T) {
	s := s3test.Start(t, s3test.WithPageSize(2))
	for _, key := range []string{"p/e", "p/a", "q", "p/c d", "p/b<&>", "p/é"} {
		s.Put(key, []byte("x"))
	}
	var keys []string
	query := url.Values{"prefix": {"p/"}}
	pages := 0
	for {
		l := list(t, s, query)
		pages++
		if l.KeyCount != len(l.Contents) {
			t.Fatalf("KeyCount = %d with %d keys", l.KeyCount, len(l.Contents))
		}
		for _, c := range l.Contents {
			keys = append(keys, c.Key)
		}
		if !l.IsTruncated {
			break
		}
		query.Set("continuation-token", l.NextContinuationToken)
	}
	if want := []string{"p/a", "p/b<&>", "p/c d", "p/e", "p/é"}; !slices.Equal(keys, want) || pages != 3 {
		t.Fatalf("keys = %q in %d pages, want %q in 3", keys, pages, want)
	}

	if l := list(t, s, url.Values{"max-keys": {"1"}}); len(l.Contents) != 1 || !l.IsTruncated {
		t.Fatalf("max-keys=1: %+v", l)
	}
	if l := list(t, s, url.Values{"max-keys": {"0"}}); len(l.Contents) != 0 || l.IsTruncated {
		t.Fatalf("max-keys=0: %+v", l)
	}
	// A page that holds the last of the names is not truncated, even when it is full.
	s.Put("full/a", nil)
	s.Put("full/b", nil)
	if l := list(t, s, url.Values{"prefix": {"full/"}}); len(l.Contents) != 2 || l.IsTruncated || l.NextContinuationToken != "" {
		t.Fatalf("a full last page: %+v", l)
	}
	encoded := list(t, s, url.Values{"prefix": {"p/c"}, "encoding-type": {"url"}})
	if len(encoded.Contents) != 1 || encoded.Contents[0].Key != "p/c+d" {
		t.Fatalf("encoding-type=url: %+v", encoded)
	}
}

func TestListRefusals(t *testing.T) {
	s := s3test.Start(t)
	for name, c := range map[string]struct {
		param, value, code string
		status             int
	}{
		"delimiter":     {"delimiter", "/", "NotImplemented", http.StatusNotImplemented},
		"max-keys":      {"max-keys", "-1", "InvalidArgument", http.StatusBadRequest},
		"encoding-type": {"encoding-type", "xml", "InvalidArgument", http.StatusBadRequest},
		"token":         {"continuation-token", "!", "InvalidArgument", http.StatusBadRequest},
		"empty token":   {"continuation-token", "", "InvalidArgument", http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			query := url.Values{"list-type": {"2"}, c.param: {c.value}}
			wantError(t, do(t, nil, s, request{method: http.MethodGet, path: "/" + s3test.Bucket, query: query}), c.status, c.code)
		})
	}
}

func TestAuthorisation(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := s3test.Start(t, s3test.WithClock(clocktest.New(now)), s3test.WithSessionToken("token"))
	s.Put("k", []byte("one"))
	valid := request{method: http.MethodGet, path: "/" + s3test.Bucket + "/k", token: "token", at: now}
	if res := do(t, nil, s, valid); res.status != http.StatusOK {
		t.Fatalf("valid: %d %s", res.status, res.body)
	}
	for _, skew := range []time.Duration{-15 * time.Minute, 15 * time.Minute} {
		r := valid
		r.at = now.Add(skew)
		if res := do(t, nil, s, r); res.status != http.StatusOK {
			t.Errorf("signed %v from the server's clock: %d %s", skew, res.status, res.body)
		}
	}

	for name, c := range map[string]struct {
		change func(*request)
		status int
		code   string
	}{
		"secret":     {func(r *request) { r.secret = "other" }, http.StatusForbidden, "SignatureDoesNotMatch"},
		"no token":   {func(r *request) { r.token = "" }, http.StatusForbidden, "SignatureDoesNotMatch"},
		"past":       {func(r *request) { r.at = now.Add(-16 * time.Minute) }, http.StatusForbidden, "RequestTimeTooSkewed"},
		"future":     {func(r *request) { r.at = now.Add(16 * time.Minute) }, http.StatusForbidden, "RequestTimeTooSkewed"},
		"body hash":  {func(r *request) { r.hash = sigv4.PayloadHash([]byte("other")) }, http.StatusBadRequest, "XAmzContentSHA256Mismatch"},
		"wrong body": {func(r *request) { r.body, r.hash = []byte("x"), sigv4.EmptyPayloadHash }, http.StatusBadRequest, "XAmzContentSHA256Mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			r := valid
			c.change(&r)
			wantError(t, do(t, nil, s, r), c.status, c.code)
		})
	}
}

func TestIntercept(t *testing.T) {
	s := s3test.Start(t)
	s.Put("k", []byte("one"))
	get := request{method: http.MethodGet, path: "/" + s3test.Bucket + "/k"}
	s.Intercept(func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	})
	if res := do(t, nil, s, get); res.status != http.StatusServiceUnavailable {
		t.Fatalf("intercepted: %d", res.status)
	}
	s.Intercept(nil)
	if res := do(t, nil, s, get); res.status != http.StatusOK {
		t.Fatalf("after removal: %d", res.status)
	}
}
