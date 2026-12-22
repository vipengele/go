package s3_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/filestore"
	"go.vipengele.org/filestore/s3"
	"go.vipengele.org/filestore/s3/s3test"
	"go.vipengele.org/filestore/storetest"
	"go.vipengele.org/httpclient"
)

func config(endpoint string) s3.Config {
	return s3.Config{Endpoint: endpoint, Region: s3test.Region, Bucket: s3test.Bucket, PathStyle: true}
}

func credentials(sessionToken string) s3.Option {
	return s3.WithCredentials(s3test.AccessKeyID, s3test.SecretAccessKey, sessionToken)
}

func newClient(t *testing.T, opts ...httpclient.Option) *httpclient.Client {
	t.Helper()
	client, err := httpclient.New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func newStore(t *testing.T, client *httpclient.Client, cfg s3.Config, opts ...s3.Option) *s3.Store {
	t.Helper()
	store, err := s3.New(client, cfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// start returns a fake server and a path-style Store over it.
func start(t *testing.T, opts ...s3test.Option) (*s3test.Server, *s3.Store) {
	t.Helper()
	server := s3test.Start(t, opts...)
	return server, newStore(t, newClient(t), config(server.URL()), credentials(""))
}

func TestConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) (filestore.Store, storetest.Writer) {
		server, store := start(t)
		return store, server
	})
}

func TestCache(t *testing.T) {
	server, store := start(t)
	testCache(t, store, server)
}

// testCache runs a Cache with a hook over store, whose files w changes. The bucket starts with no
// object under "cache/".
func testCache(t *testing.T, store filestore.Store, w storetest.Writer) {
	t.Helper()
	w.Put("cache/a", []byte("one"))
	w.Put("cache/b c", []byte("one"))

	clk := clocktest.New(time.Unix(0, 0))
	cache := filestore.New(store, filestore.Config{Interval: time.Minute},
		filestore.WithClock(clk), filestore.WithLogger(logging.Discard()))
	cache.RegisterPrefix("cache/", func(_ context.Context, f filestore.File) error {
		if string(f.Content) == "bad" {
			return errors.New("refused")
		}
		return nil
	})
	if err := cache.Load(t.Context()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- cache.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	}()
	wait := func() {
		for deadline := time.Now().Add(10 * time.Second); clk.Pending() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("Run did not sleep")
			}
		}
	}
	// round runs one refresh: Run sleeps before and after it.
	round := func() {
		wait()
		clk.Advance(time.Minute)
		wait()
	}
	assert := func(name, want string) {
		t.Helper()
		if f, ok := cache.Get(name); !ok || string(f.Content) != want {
			t.Fatalf("Get(%q) = %q, %v, want %q", name, f.Content, ok, want)
		}
	}

	assert("cache/a", "one")
	assert("cache/b c", "one")

	w.Put("cache/a", []byte("two"))
	w.Put("cache/b c", []byte("bad"))
	round()
	assert("cache/a", "two")
	assert("cache/b c", "one")

	w.Delete("cache/a")
	round()
	if _, ok := cache.Get("cache/a"); ok {
		t.Fatal("a deleted file under a prefix is still served")
	}
}

func TestReadAnswers(t *testing.T) {
	server, store := start(t)
	server.Put("a", []byte("one"))

	f, err := store.Read(t.Context(), "a", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(t.Context(), "a", f.Version); !errors.Is(err, filestore.ErrNotModified) {
		t.Errorf("err = %v, want ErrNotModified", err)
	}
	for _, name := range []string{"missing", ""} {
		if _, err := store.Read(t.Context(), name, ""); !errors.Is(err, filestore.ErrNotFound) {
			t.Errorf("Read(%q) err = %v, want ErrNotFound", name, err)
		}
	}

	cfg := config(server.URL())
	cfg.Bucket = "absent"
	other := newStore(t, newClient(t), cfg, credentials(""))
	_, err = other.Read(t.Context(), "a", "")
	if err == nil || errors.Is(err, filestore.ErrNotFound) || !strings.Contains(err.Error(), "NoSuchBucket") {
		t.Errorf("Read from a missing bucket: err = %v, want a NoSuchBucket error", err)
	}
	if _, err := other.List(t.Context(), ""); err == nil {
		t.Error("List of a missing bucket succeeded")
	}
}

func TestKeysRoundTrip(t *testing.T) {
	server, store := start(t)
	names := []string{
		"a b", "a+b", "q?x=1&y=2", "frag#ment", "100%", "%2F", "../up", "a/./b/..", "a//b",
		"/leading", "trailing/", "é/日本語", "<&>",
	}
	for _, name := range names {
		server.Put(name, []byte(name))
	}
	for _, name := range names {
		f, err := store.Read(t.Context(), name, "")
		if err != nil || string(f.Content) != name {
			t.Errorf("Read(%q) = %q, %v", name, f.Content, err)
		}
		got, err := store.List(t.Context(), name)
		if err != nil || !slices.Contains(got, name) {
			t.Errorf("List(%q) = %q, %v", name, got, err)
		}
	}
}

func TestListPages(t *testing.T) {
	server, store := start(t, s3test.WithPageSize(2))
	want := []string{"p/a b", "p/c+d", "p/e", "p/f", "p/g"}
	for _, name := range want {
		server.Put(name, nil)
	}
	var mu sync.Mutex
	pages := 0
	server.Intercept(func(_ http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		pages++
		return false
	})

	got, err := store.List(t.Context(), "p/")
	if err != nil || !slices.Equal(got, want) || pages != 3 {
		t.Fatalf("List = %q, %v in %d pages, want %q in 3", got, err, pages, want)
	}
}

func TestListRefusesAnUnusableAnswer(t *testing.T) {
	for name, body := range map[string]string{
		"not a listing":        "<html></html>",
		"truncated, no token":  "<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>",
		"malformed key escape": "<ListBucketResult><EncodingType>url</EncodingType><Contents><Key>%zz</Key></Contents></ListBucketResult>",
	} {
		t.Run(name, func(t *testing.T) {
			server, store := start(t)
			server.Intercept(func(w http.ResponseWriter, _ *http.Request) bool {
				_, _ = io.WriteString(w, body)
				return true
			})
			if got, err := store.List(t.Context(), ""); err == nil {
				t.Fatalf("List = %q, want an error", got)
			}
		})
	}
}

// The content of an object is its stored bytes, so no compression is asked for.
func TestReadAsksForNoEncoding(t *testing.T) {
	server, store := start(t)
	server.Put("a", []byte("one"))
	server.Intercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if got := r.Header.Get("Accept-Encoding"); got != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity", got)
		}
		return false
	})
	if _, err := store.Read(t.Context(), "a", ""); err != nil {
		t.Fatal(err)
	}
}

func TestSessionToken(t *testing.T) {
	server := s3test.Start(t, s3test.WithSessionToken("the-session-token"))
	server.Put("a", []byte("one"))

	store := newStore(t, newClient(t), config(server.URL()), credentials("the-session-token"))
	if _, err := store.Read(t.Context(), "a", ""); err != nil {
		t.Fatal(err)
	}
	without := newStore(t, newClient(t), config(server.URL()), credentials(""))
	if _, err := without.Read(t.Context(), "a", ""); err == nil {
		t.Fatal("Read without the session token succeeded")
	}
}

// A session token is a credential of the endpoint alone, so a redirect to another authority is
// followed without it.
func TestSessionTokenIsDroppedOnARedirectToAnotherAuthority(t *testing.T) {
	const token = "the-session-token"
	reached := make(chan http.Header, 1)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- r.Header.Clone()
		_, _ = io.WriteString(w, "one")
	}))
	t.Cleanup(other.Close)
	server := s3test.Start(t, s3test.WithSessionToken(token))
	server.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if got := r.Header.Get("X-Amz-Security-Token"); got != token {
			t.Errorf("X-Amz-Security-Token to the endpoint = %q, want %q", got, token)
		}
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
		return true
	})
	store := newStore(t, newClient(t), config(server.URL()), credentials(token))

	if _, err := store.Read(t.Context(), "a", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case header := <-reached:
		if got := header.Get("X-Amz-Security-Token"); got != "" {
			t.Errorf("X-Amz-Security-Token to another authority = %q, want none", got)
		}
		if got := header.Get("Authorization"); got != "" {
			t.Errorf("Authorization to another authority = %q, want none", got)
		}
	default:
		t.Fatal("the redirect was not followed")
	}
}

func TestVirtualHostStyle(t *testing.T) {
	server := s3test.Start(t)
	server.Put("dir/a b", []byte("one"))
	address := strings.TrimPrefix(server.URL(), "http://")
	transport := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	client := newClient(t, httpclient.WithEngine(httpclient.NewClientEngine(&http.Client{Transport: transport})))
	cfg := config("http://s3.test")
	cfg.PathStyle = false
	store := newStore(t, client, cfg, credentials(""))

	server.Intercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Host != s3test.Bucket+".s3.test" {
			t.Errorf("Host = %q", r.Host)
		}
		return false
	})
	f, err := store.Read(t.Context(), "dir/a b", "")
	if err != nil || string(f.Content) != "one" {
		t.Fatalf("Read = %q, %v", f.Content, err)
	}
	got, err := store.List(t.Context(), "dir/")
	if err != nil || !slices.Equal(got, []string{"dir/a b"}) {
		t.Fatalf("List = %q, %v", got, err)
	}
}

// twice is a retry policy of two attempts with no wait between them.
type twice struct{}

func (twice) Name() string { return "s3" }

func (twice) Do(ctx context.Context, op func(context.Context) error) error {
	if op(ctx) == nil {
		return nil
	}
	return op(ctx)
}

func TestRetriedRequestIsSignedAgain(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	server := s3test.Start(t, s3test.WithClock(clk))
	server.Put("a", []byte("one"))

	retry, err := httpclient.RetryFilter(twice{})
	if err != nil {
		t.Fatal(err)
	}
	store := newStore(t, newClient(t, httpclient.WithFilter(retry)), config(server.URL()),
		credentials(""), s3.WithClock(clk))

	var mu sync.Mutex
	var sent []http.Header
	server.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, r.Header.Clone())
		if len(sent) > 1 {
			return false
		}
		clk.Advance(time.Minute)
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	})

	if _, err := store.Read(t.Context(), "a", ""); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 {
		t.Fatalf("attempts = %d, want 2", len(sent))
	}
	for _, name := range []string{"X-Amz-Date", "Authorization"} {
		if sent[0].Get(name) == sent[1].Get(name) {
			t.Errorf("both attempts carry the same %s", name)
		}
	}
}

// A Filter of the client, such as a retry policy of the caller's own, reads the attribute to decide
// whether a request may be sent again.
func TestRequestsAreMarkedIdempotent(t *testing.T) {
	server := s3test.Start(t)
	server.Put("a", []byte("one"))
	requests := 0
	filter := httpclient.NewFilter("idempotent", httpclient.OrderRetry, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			requests++
			if marked, _ := httpclient.Idempotent().Get(httpclient.AttributesFrom(req.Context())); !marked {
				t.Errorf("%s %s is not marked idempotent", req.Method, req.URL)
			}
			return next.RoundTrip(req)
		})
	})
	store := newStore(t, newClient(t, httpclient.WithFilter(filter)), config(server.URL()), credentials(""))

	if _, err := store.Read(t.Context(), "a", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want 2", requests)
	}
}

func TestAnErrorResponseWithoutACodeIsReportedByItsStatus(t *testing.T) {
	server, store := start(t)
	server.Intercept(func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "bad gateway")
		return true
	})
	_, err := store.Read(t.Context(), "a", "")
	if err == nil || !strings.HasSuffix(strings.TrimSpace(err.Error()), "status 502") {
		t.Fatalf("Read err = %v, want one that ends with the status", err)
	}
}

func TestNoCredentialInErrorsOrLogs(t *testing.T) {
	const (
		secret = "wrong-secret-access-key"
		token  = "the-session-token"
	)
	server := s3test.Start(t, s3test.WithSessionToken(token))
	var mu sync.Mutex
	leaks := []string{secret, token, s3test.SecretAccessKey}
	fail := 0
	server.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		leaks = append(leaks, r.Header.Get("Authorization"))
		if fail != 0 {
			w.WriteHeader(fail)
			return true
		}
		return false
	})
	store := newStore(t, newClient(t), config(server.URL()), s3.WithCredentials(s3test.AccessKeyID, secret, token))

	var written bytes.Buffer
	recorder := logtest.New()
	logger := logging.Wrap(slog.NewTextHandler(&written, nil),
		logging.HandlerOptions{Downstream: []slog.Handler{recorder}})

	var texts []string
	exercise := func() {
		_, readErr := store.Read(t.Context(), "a", "")
		_, listErr := store.List(t.Context(), "")
		cache := filestore.New(store, filestore.Config{}, filestore.WithLogger(logger))
		cache.Register("a", func(context.Context, filestore.File) error { return nil })
		cache.RegisterPrefix("p/", func(context.Context, filestore.File) error { return nil })
		for _, err := range []error{readErr, listErr, cache.Load(t.Context())} {
			if err == nil {
				t.Fatal("want an error")
			}
			texts = append(texts, err.Error())
		}
	}
	exercise() // the signature is refused
	mu.Lock()
	fail = http.StatusInternalServerError
	mu.Unlock()
	exercise()
	server.Intercept(func(http.ResponseWriter, *http.Request) bool { panic(http.ErrAbortHandler) })
	exercise() // the connection is cut

	if len(recorder.Records()) == 0 {
		t.Fatal("no record captured")
	}
	texts = append(texts, written.String(), fmt.Sprint(recorder.Records()), fmt.Sprintf("%v %+v %#v", store, store, store))
	for _, leak := range leaks {
		for _, text := range texts {
			if leak != "" && strings.Contains(text, leak) {
				t.Fatalf("%q holds a credential", text)
			}
		}
	}
}

func TestNewAcceptsHTTPAndHTTPS(t *testing.T) {
	for _, endpoint := range []string{"http://s3.test", "https://s3.test"} {
		if _, err := s3.New(newClient(t), config(endpoint), credentials("")); err != nil {
			t.Errorf("New with the endpoint %q: %v", endpoint, err)
		}
	}
}

func TestNewRefuses(t *testing.T) {
	valid := config("http://s3.test")
	for name, test := range map[string]struct {
		change func(*s3.Config)
		opts   []s3.Option
	}{
		"no credentials": {},
		"no secret":      {opts: []s3.Option{s3.WithCredentials("id", "", "")}},
		"no access key":  {opts: []s3.Option{s3.WithCredentials("", "secret", "")}},
		"no endpoint":    {change: func(c *s3.Config) { c.Endpoint = "" }},
		"relative":       {change: func(c *s3.Config) { c.Endpoint = "s3.test" }},
		"other scheme":   {change: func(c *s3.Config) { c.Endpoint = "ftp://s3.test" }},
		"query":          {change: func(c *s3.Config) { c.Endpoint += "?a=1" }},
		"userinfo":       {change: func(c *s3.Config) { c.Endpoint = "http://u:hunter2@s3.test" }},
		"no region":      {change: func(c *s3.Config) { c.Region = "" }},
		"no bucket":      {change: func(c *s3.Config) { c.Bucket = "" }},
		"slash bucket":   {change: func(c *s3.Config) { c.Bucket = "a/b" }},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, opts := valid, test.opts
			if test.change != nil {
				test.change(&cfg)
				opts = []s3.Option{credentials("")}
			}
			_, err := s3.New(newClient(t), cfg, opts...)
			if err == nil || strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("New err = %v", err)
			}
		})
	}
}
