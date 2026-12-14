package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// wireRecorder is an Engine that counts the requests it receives and keeps the body of the last.
type wireRecorder struct {
	mu    sync.Mutex
	calls atomic.Int64
	body  string
}

func (rec *wireRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	rec.calls.Add(1)

	var body string

	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}

		body = string(data)
	}

	rec.mu.Lock()
	rec.body = body
	rec.mu.Unlock()

	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
}

func newTestClient(t *testing.T, opts ...Option) (*Client, *wireRecorder) {
	t.Helper()

	rec := &wireRecorder{}

	c, err := New(append([]Option{WithEngine(rec)}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return c, rec
}

func sendOK(t *testing.T, r *Request) *http.Request {
	t.Helper()

	resp, req, err := r.send(context.Background())
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	return req
}

func TestClientMethods(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithBaseURL("https://api.example.com"))

	for want, r := range map[string]*Request{
		http.MethodGet:    c.Get("/x"),
		http.MethodPost:   c.Post("/x"),
		http.MethodPut:    c.Put("/x"),
		http.MethodPatch:  c.Patch("/x"),
		http.MethodDelete: c.Delete("/x"),
		"PROPFIND":        c.Request("PROPFIND", "/x"),
	} {
		if got := sendOK(t, r).Method; got != want {
			t.Errorf("method = %q, want %q", got, want)
		}
	}
}

func TestRequestBranchesAreIndependent(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithBaseURL("https://api.example.com"))

	root := c.Get("/x").Header("X-Root", "1").Query("q", "root").Attr(func(*Attributes) {})
	a := root.Header("X-Branch", "a").Query("q", "a").Attr(func(*Attributes) {})
	b := root.Header("X-Branch", "b").Query("q", "b")

	if got := sendOK(t, a); got.Header.Get("X-Branch") != "a" || got.URL.RawQuery != "q=root&q=a" {
		t.Errorf("a: X-Branch = %q, query = %q", got.Header.Get("X-Branch"), got.URL.RawQuery)
	}

	if got := sendOK(t, b); got.Header.Get("X-Branch") != "b" || got.URL.RawQuery != "q=root&q=b" {
		t.Errorf("b: X-Branch = %q, query = %q", got.Header.Get("X-Branch"), got.URL.RawQuery)
	}

	if got := sendOK(t, root); got.Header.Get("X-Branch") != "" || got.URL.RawQuery != "q=root" {
		t.Errorf("root: X-Branch = %q, query = %q", got.Header.Get("X-Branch"), got.URL.RawQuery)
	}

	if len(root.attrs) != 1 || len(a.attrs) != 2 || len(b.attrs) != 1 {
		t.Errorf("attrs = %d, %d, %d, want 1, 2, 1", len(root.attrs), len(a.attrs), len(b.attrs))
	}
}

func TestRequestConcurrentSends(t *testing.T) {
	t.Parallel()

	c, rec := newTestClient(t, WithBaseURL("https://api.example.com"), WithHeader("X-Default", "d"))
	r := c.Post("/x").Header("X-Req", "r").Query("q", "1").BodyJSON(map[string]int{"n": 1}).
		Attr(func(a *Attributes) { NewKey[string]("k").Set(a, "v") })

	const n = 16

	var wg sync.WaitGroup

	for range n {
		wg.Go(func() {
			resp, req, err := r.send(context.Background())
			if err != nil {
				t.Errorf("send: %v", err)

				return
			}

			_ = resp.Body.Close()

			req.Header.Set("X-Req", "changed")
		})
	}

	wg.Wait()

	if got := rec.calls.Load(); got != n {
		t.Fatalf("calls = %d, want %d", got, n)
	}

	if got := sendOK(t, r).Header.Get("X-Req"); got != "r" {
		t.Errorf("X-Req = %q after sends, want r", got)
	}
}

func TestRequestURL(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		base, raw string
		query     [2]string
		want      string
	}{
		"base path":            {base: "https://api.example.com/v1", raw: "/repos", want: "https://api.example.com/v1/repos"},
		"no leading slash":     {base: "https://api.example.com/v1", raw: "repos", want: "https://api.example.com/v1/repos"},
		"base trailing slash":  {base: "https://api.example.com/v1/", raw: "/repos", want: "https://api.example.com/v1/repos"},
		"both slashes":         {base: "https://api.example.com/v1/", raw: "repos/", want: "https://api.example.com/v1/repos/"},
		"base with no path":    {base: "https://api.example.com", raw: "repos", want: "https://api.example.com/repos"},
		"base root path":       {base: "https://api.example.com/", raw: "/repos", want: "https://api.example.com/repos"},
		"escaped path":         {base: "https://api.example.com/v1", raw: "/a%2Fb", want: "https://api.example.com/v1/a%2Fb"},
		"query in URL":         {base: "https://api.example.com/v1", raw: "/repos?a=1", want: "https://api.example.com/v1/repos?a=1"},
		"query merged":         {base: "https://api.example.com/v1", raw: "/repos?a=1", query: [2]string{"b", "x y&z"}, want: "https://api.example.com/v1/repos?a=1&b=x+y%26z"},
		"query only":           {base: "https://api.example.com/v1", raw: "/repos", query: [2]string{"b", "2"}, want: "https://api.example.com/v1/repos?b=2"},
		"same authority":       {base: "https://api.example.com/v1", raw: "https://api.example.com/other", want: "https://api.example.com/other"},
		"default port":         {base: "https://api.example.com/v1", raw: "https://api.example.com:443/x", want: "https://api.example.com:443/x"},
		"scheme case":          {base: "https://api.example.com", raw: "HTTPS://API.example.com/x", want: "https://API.example.com/x"},
		"no base absolute":     {raw: "http://other.example/x?a=1", query: [2]string{"b", "2"}, want: "http://other.example/x?a=1&b=2"},
		"no base absolute tls": {raw: "https://other.example", want: "https://other.example"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var opts []Option
			if tc.base != "" {
				opts = append(opts, WithBaseURL(tc.base))
			}

			c, _ := newTestClient(t, opts...)

			r := c.Get(tc.raw)
			if tc.query[0] != "" {
				r = r.Query(tc.query[0], tc.query[1])
			}

			if got := sendOK(t, r).URL.String(); got != tc.want {
				t.Errorf("URL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRequestURLRefused(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ base, raw string }{
		"other host":         {base: "https://api.example.com", raw: "https://other.example/x"},
		"other port":         {base: "https://api.example.com", raw: "https://api.example.com:8443/x"},
		"other scheme":       {base: "https://api.example.com", raw: "http://api.example.com/x"},
		"no scheme":          {base: "https://api.example.com", raw: "//other.example/x"},
		"no scheme no base":  {raw: "//other.example/x"},
		"dot dot":            {base: "https://api.example.com/v1", raw: "/../admin"},
		"inner dot dot":      {base: "https://api.example.com/v1", raw: "a/../../admin"},
		"escaped dot dot":    {base: "https://api.example.com/v1", raw: "/%2e%2e/admin"},
		"dot":                {base: "https://api.example.com/v1", raw: "./x"},
		"relative no base":   {raw: "/x"},
		"ftp no base":        {raw: "ftp://other.example/x"},
		"ftp with base":      {base: "https://api.example.com", raw: "ftp://api.example.com/x"},
		"absolute no host":   {raw: "https:///x"},
		"unparsable":         {base: "https://api.example.com", raw: "http://[::1"},
		"localhost spelling": {base: "http://localhost:8080", raw: "http://LOCALHOST:8080/x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var opts []Option
			if tc.base != "" {
				opts = append(opts, WithBaseURL(tc.base))
			}

			c, rec := newTestClient(t, opts...)

			opened := false

			resp, req, err := c.Post(tc.raw).Body(func() (io.ReadCloser, error) {
				opened = true

				return io.NopCloser(strings.NewReader("x")), nil
			}, "").send(context.Background())

			var ce *ConfigError
			if !errors.As(err, &ce) || ce.Field != "URL" {
				t.Fatalf("send(%q) error = %v, want *ConfigError for URL", tc.raw, err)
			}

			if resp != nil || req != nil || rec.calls.Load() != 0 || opened {
				t.Errorf("resp = %v, req = %v, calls = %d, opened = %v; want nothing built or sent",
					resp, req, rec.calls.Load(), opened)
			}
		})
	}
}

func TestRequestBodies(t *testing.T) {
	t.Parallel()

	c, rec := newTestClient(t, WithBaseURL("https://api.example.com"))

	opens := 0

	for name, tc := range map[string]struct {
		r           *Request
		body        string
		contentType string
		length      int64
	}{
		"json":  {r: c.Post("/x").BodyJSON(map[string]int{"n": 1}), body: `{"n":1}`, contentType: "application/json", length: 7},
		"bytes": {r: c.Post("/x").BodyBytes([]byte("raw"), "text/plain"), body: "raw", contentType: "text/plain", length: 3},
		"empty": {r: c.Post("/x").BodyBytes(nil, ""), length: 0},
		"func": {
			r: c.Post("/x").Body(func() (io.ReadCloser, error) {
				opens++

				return io.NopCloser(strings.NewReader("stream")), nil
			}, "application/octet-stream"),
			body: "stream", contentType: "application/octet-stream", length: 0,
		},
	} {
		req := sendOK(t, tc.r)

		if rec.body != tc.body || req.Header.Get("Content-Type") != tc.contentType || req.ContentLength != tc.length {
			t.Errorf("%s: body = %q, Content-Type = %q, length = %d; want %q, %q, %d", name,
				rec.body, req.Header.Get("Content-Type"), req.ContentLength, tc.body, tc.contentType, tc.length)
		}

		if req.GetBody == nil {
			t.Fatalf("%s: GetBody is nil", name)
		}

		for range 2 {
			rc, err := req.GetBody()
			if err != nil {
				t.Fatalf("%s: GetBody: %v", name, err)
			}

			data, _ := io.ReadAll(rc)
			_ = rc.Close()

			if string(data) != tc.body {
				t.Errorf("%s: GetBody yields %q, want %q", name, data, tc.body)
			}
		}
	}

	if opens != 3 {
		t.Errorf("Body function called %d times, want 3: the first attempt and two replays", opens)
	}
}

func TestBodyBytesCopiesAtCall(t *testing.T) {
	t.Parallel()

	c, rec := newTestClient(t, WithBaseURL("https://api.example.com"))

	b := []byte("before")
	r := c.Post("/x").BodyBytes(b, "")
	copy(b, "AFTER!")

	sendOK(t, r)

	if rec.body != "before" {
		t.Errorf("body = %q, want before", rec.body)
	}
}

func TestBodyJSONEncodesAtEachSend(t *testing.T) {
	t.Parallel()

	c, rec := newTestClient(t, WithBaseURL("https://api.example.com"))

	v := map[string]int{"n": 1}
	r := c.Post("/x").BodyJSON(v)

	sendOK(t, r)

	first := rec.body
	v["n"] = 2

	sendOK(t, r)

	if first != `{"n":1}` || rec.body != `{"n":2}` {
		t.Errorf("bodies = %q, %q; want each send to encode the value as it is", first, rec.body)
	}
}

func TestBodyJSONEncodeErrorSendsNothing(t *testing.T) {
	t.Parallel()

	c, rec := newTestClient(t, WithBaseURL("https://api.example.com"))

	_, req, err := c.Post("/x").BodyJSON(make(chan int)).send(context.Background())

	var unsupported *json.UnsupportedTypeError
	if !errors.As(err, &unsupported) {
		t.Fatalf("send error = %v, want it to wrap the *json.UnsupportedTypeError", err)
	}

	if req != nil || rec.calls.Load() != 0 {
		t.Errorf("req = %v, calls = %d; want nothing sent", req, rec.calls.Load())
	}
}

func TestBodyFuncErrors(t *testing.T) {
	t.Parallel()

	c, rec := newTestClient(t, WithBaseURL("https://api.example.com"))

	errOpen := errors.New("open failed")

	_, _, err := c.Post("/x").Body(func() (io.ReadCloser, error) { return nil, errOpen }, "").send(context.Background())
	if !errors.Is(err, errOpen) {
		t.Errorf("send error = %v, want it to wrap %v", err, errOpen)
	}

	_, _, err = c.Post("/x").Body(nil, "").send(context.Background())

	var ce *ConfigError
	if !errors.As(err, &ce) || ce.Field != "Body" {
		t.Errorf("nil Body error = %v, want *ConfigError for Body", err)
	}

	if rec.calls.Load() != 0 {
		t.Errorf("calls = %d, want 0", rec.calls.Load())
	}
}

func TestNothingSentUntilSend(t *testing.T) {
	t.Parallel()

	c, rec := newTestClient(t, WithBaseURL("https://api.example.com"))

	r := c.Post("/x").Header("A", "b").Query("q", "1").BodyJSON(1).BodyBytes([]byte("x"), "").
		Attr(func(*Attributes) { t.Error("Attr function ran before send") }).
		MaxResponseBytes(1).MaxResponseErrorBytes(1)

	if rec.calls.Load() != 0 {
		t.Fatalf("calls = %d after building, want 0", rec.calls.Load())
	}

	_ = r
}

func TestRequestHeaders(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithBaseURL("https://api.example.com"),
		WithHeader("X-Default", "d"), WithHeader("X-Shared", "client"), WithHeader("Content-Type", "text/client"))

	req := sendOK(t, c.Get("/x").Header("X-Shared", "request").Header("x-own", "o"))

	for key, want := range map[string]string{
		"X-Default": "d", "X-Shared": "request", "X-Own": "o", "Content-Type": "text/client",
	} {
		if got := req.Header.Values(key); len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q, want [%q]", key, got, want)
		}
	}

	if got := sendOK(t, c.Post("/x").BodyJSON(1)).Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("BodyJSON Content-Type = %q over a client default, want application/json", got)
	}

	set := c.Post("/x").Header("Content-Type", "application/merge-patch+json").BodyJSON(1)
	if got := sendOK(t, set).Header.Values("Content-Type"); len(got) != 1 || got[0] != "application/merge-patch+json" {
		t.Errorf("Content-Type = %q, want the request's header", got)
	}
}

func TestRequestHostHeaderIsRefused(t *testing.T) {
	t.Parallel()

	terminals := map[string]func(*Request) error{
		"JSON": func(r *Request) error {
			var out any

			return r.JSON(context.Background(), &out)
		},
		"Text": func(r *Request) error {
			_, err := r.Text(context.Background())

			return err
		},
		"Do": func(r *Request) error { return r.Do(context.Background()) },
		"Response": func(r *Request) error {
			resp, err := r.Response(context.Background())
			if resp != nil {
				t.Errorf("Response returned a response with error %v", err)
			}

			return err
		},
	}

	for name, tc := range map[string]struct {
		opts []Option
		set  func(*Request) *Request
	}{
		"Header":           {set: func(r *Request) *Request { return r.Header("Host", "virtual.example") }},
		"Header lowercase": {set: func(r *Request) *Request { return r.Header("host", "virtual.example") }},
		"WithHeader":       {opts: []Option{WithHeader("Host", "virtual.example")}},
		"WithHeader lower": {opts: []Option{WithHeader("host", "virtual.example")}},
		"Header and client": {opts: []Option{WithHeader("HOST", "client.example")},
			set: func(r *Request) *Request { return r.Header("Host", "virtual.example") }},
	} {
		for terminal, call := range terminals {
			t.Run(name+"/"+terminal, func(t *testing.T) {
				t.Parallel()

				var calls atomic.Int64

				engine := TransportFunc(func(*http.Request) (*http.Response, error) {
					calls.Add(1)

					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				})

				c, err := New(append([]Option{WithBaseURL("https://api.example.com"), WithEngine(engine)},
					tc.opts...)...)
				if err != nil {
					t.Fatalf("New: %v", err)
				}

				r := c.Get("/x")
				if tc.set != nil {
					r = tc.set(r)
				}

				var ce *ConfigError
				if err := call(r); !errors.As(err, &ce) || ce.Field != "Header" {
					t.Fatalf("%s error = %v, want *ConfigError for Header", terminal, err)
				}

				if got := calls.Load(); got != 0 {
					t.Errorf("calls = %d, want 0", got)
				}
			})
		}
	}
}

func TestRequestAttributes(t *testing.T) {
	t.Parallel()

	key := NewKey[string]("tenant")

	var seen string

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		seen, _ = key.Get(AttributesFrom(req.Context()))

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})

	c, err := New(WithBaseURL("https://api.example.com"), WithEngine(engine))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	r := c.Get("/x").Attr(func(a *Attributes) { key.Set(a, "first") }).Attr(func(a *Attributes) {
		v, _ := key.Get(a)
		key.Set(a, v+"+second")
	})

	sendOK(t, r)

	if seen != "first+second" {
		t.Errorf("engine saw %q, want first+second", seen)
	}

	ctx := WithAttributes(context.Background())

	resp, _, err := r.send(ctx)
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	_ = resp.Body.Close()

	if got, _ := key.Get(AttributesFrom(ctx)); got != "first+second" {
		t.Errorf("caller's Attributes hold %q, want first+second", got)
	}
}

func TestRequestCarriesTheBaseURL(t *testing.T) {
	t.Parallel()

	var (
		got   *url.URL
		found bool
	)

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		got, found = BaseURL(AttributesFrom(req.Context()))

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})

	c, err := New(WithBaseURL("https://api.example.com/v1"), WithEngine(engine))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	sendOK(t, c.Get("/x"))

	if !found || got.String() != "https://api.example.com/v1" {
		t.Fatalf("BaseURL = %v, %v; want https://api.example.com/v1", got, found)
	}

	got.Host = "evil.example"

	sendOK(t, c.Get("/x"))

	if got.String() != "https://api.example.com/v1" {
		t.Errorf("a second request saw %v after the first was mutated", got)
	}

	override, _ := url.Parse("https://other.example")

	sendOK(t, c.Get("/x").Attr(func(a *Attributes) { baseURLKey().Set(a, override) }))

	if got != override {
		t.Errorf("BaseURL = %v, want the Attr's value", got)
	}

	c, err = New(WithEngine(engine))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	sendOK(t, c.Get("http://x.example/y"))

	if found {
		t.Errorf("a Client without a base URL carried %v", got)
	}
}

func TestRequestCarriesNoBaseURLOfAnotherClientOnASharedContext(t *testing.T) {
	t.Parallel()

	var (
		got   *url.URL
		found bool
	)

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		got, found = BaseURL(AttributesFrom(req.Context()))

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})

	withBase, err := New(WithBaseURL("https://api.example.com"), WithEngine(engine))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	withoutBase, err := New(WithEngine(engine))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := WithAttributes(context.Background())

	if err := withBase.Get("/x").Do(ctx); err != nil {
		t.Fatal(err)
	}

	if !found {
		t.Fatal("the Client with a base URL carried none")
	}

	if err := withoutBase.Get("http://x.example/y").Do(ctx); err != nil {
		t.Fatal(err)
	}

	if found || got != nil {
		t.Errorf("BaseURL = %v, %v; want nil, false", got, found)
	}

	if got, found := BaseURL(AttributesFrom(ctx)); found || got != nil {
		t.Errorf("BaseURL of the shared context = %v, %v; want nil, false", got, found)
	}
}

func TestSendPassesFilterError(t *testing.T) {
	t.Parallel()

	errFilter := errors.New("refused")

	c, err := New(WithBaseURL("https://api.example.com"), WithEngine(TransportFunc(
		func(*http.Request) (*http.Response, error) { return nil, errFilter })))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	resp, req, err := c.Delete("/x?token=secret").send(context.Background())
	if !errors.Is(err, errFilter) || resp != nil {
		t.Fatalf("send = %v, %v; want nil and %v", resp, err, errFilter)
	}

	if req == nil || req.Method != http.MethodDelete || redirectLocation(req.URL) != "https://api.example.com/x" {
		t.Errorf("req = %v, want the DELETE it built", req)
	}
}

func TestSendRefusesBadMethod(t *testing.T) {
	t.Parallel()

	c, rec := newTestClient(t, WithBaseURL("https://api.example.com"))

	_, req, err := c.Request("BAD METHOD", "/x").send(context.Background())
	if err == nil || req != nil || rec.calls.Load() != 0 {
		t.Errorf("send = %v, %v, calls %d; want an error and nothing sent", req, err, rec.calls.Load())
	}
}

func TestMaxResponseOverrides(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithMaxResponseBytes(100), WithMaxResponseErrorBytes(10))

	r := c.Get("https://api.example.com/x")
	if r.maxResponseBytes != 100 || r.maxResponseErrorBytes != 10 {
		t.Errorf("caps = %d, %d; want the client's 100, 10", r.maxResponseBytes, r.maxResponseErrorBytes)
	}

	for _, tc := range []struct {
		n, wantBytes, wantError int64
	}{
		{n: 5, wantBytes: 5, wantError: 5},
		{n: 0, wantBytes: defaultMaxResponseBytes, wantError: defaultMaxResponseErrorBytes},
		{n: -1, wantBytes: unlimited, wantError: unlimited},
	} {
		got := r.MaxResponseBytes(tc.n).MaxResponseErrorBytes(tc.n)
		if got.maxResponseBytes != tc.wantBytes || got.maxResponseErrorBytes != tc.wantError {
			t.Errorf("n = %d: caps = %d, %d; want %d, %d", tc.n,
				got.maxResponseBytes, got.maxResponseErrorBytes, tc.wantBytes, tc.wantError)
		}
	}

	if r.maxResponseBytes != 100 || r.maxResponseErrorBytes != 10 {
		t.Errorf("original caps changed to %d, %d", r.maxResponseBytes, r.maxResponseErrorBytes)
	}
}

func TestRequestQueryBranchesShareNoState(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithBaseURL("https://api.example.com"))

	base := c.Get("/x").Query("a", "1").Query("b", "2")
	left := base.Query("c", "left").Query("a", "3")
	right := base.Query("c", "right")

	for name, tc := range map[string]struct {
		r    *Request
		want string
	}{
		"base":  {base, "a=1&b=2"},
		"left":  {left, "a=1&a=3&b=2&c=left"},
		"right": {right, "a=1&b=2&c=right"},
	} {
		if got := sendOK(t, tc.r).URL.RawQuery; got != tc.want {
			t.Errorf("%s: query = %q, want %q", name, got, tc.want)
		}
	}
}

func TestRequestQueryEncodingIsHeldByTheHeadOnly(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithBaseURL("https://api.example.com"))

	r := c.Get("/x")
	heads := []*Request{r}

	for i := range 5 {
		r = r.Query("k", strconv.Itoa(i))
		heads = append(heads, r)
	}

	for _, h := range heads {
		_ = sendOK(t, h)
	}

	// The memos belong to the Requests; the nodes carry none, so a Request holds one encoded
	// string however many prefixes were sent.
	for i, h := range heads {
		if (i == 0) != (h.queryMemo == nil) {
			t.Errorf("head %d: queryMemo nil = %v", i, h.queryMemo == nil)
		}
	}

	branch := r.Header("X-A", "1").Query("z", "9")
	if got, want := sendOK(t, branch).URL.RawQuery, "k=0&k=1&k=2&k=3&k=4&z=9"; got != want {
		t.Errorf("branch query = %q, want %q", got, want)
	}

	sibling := r.Header("X-B", "2")
	if sibling.queryMemo != r.queryMemo {
		t.Error("a copy made by Header does not share the query memo")
	}

	if got, want := sendOK(t, sibling).URL.RawQuery, "k=0&k=1&k=2&k=3&k=4"; got != want {
		t.Errorf("sibling query = %q, want %q", got, want)
	}

	if got, want := sendOK(t, heads[2]).URL.RawQuery, "k=0&k=1"; got != want {
		t.Errorf("earlier head query = %q, want %q", got, want)
	}
}

func TestRequestQueryManyParametersKeepInsertionOrder(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithBaseURL("https://api.example.com"))

	r := c.Get("/x?fixed=0")
	want := url.Values{}

	for i := range 200 {
		key := "k" + strconv.Itoa(i%7)
		value := strconv.Itoa(i)
		r = r.Query(key, value)

		want.Add(key, value)
	}

	if got, wantQuery := sendOK(t, r).URL.RawQuery, "fixed=0&"+want.Encode(); got != wantQuery {
		t.Errorf("query = %q, want %q", got, wantQuery)
	}
}

func TestRequestQueryConcurrentSends(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithBaseURL("https://api.example.com"))
	base := c.Get("/x").Query("a", "1").Query("a", "2")

	var wg sync.WaitGroup

	for i := range 16 {
		wg.Go(func() {
			r := base.Query("n", strconv.Itoa(i))

			resp, req, err := r.send(context.Background())
			if err != nil {
				t.Errorf("send: %v", err)

				return
			}

			_ = resp.Body.Close()

			if want := "a=1&a=2&n=" + strconv.Itoa(i); req.URL.RawQuery != want {
				t.Errorf("query = %q, want %q", req.URL.RawQuery, want)
			}
		})
	}

	wg.Wait()
}

func TestBodyPrepareFailureReturnsZeroValues(t *testing.T) {
	t.Parallel()

	errEncode := errors.New("encode failed")

	cases := []struct {
		name string
		body *requestBody
	}{
		{"encode error", &requestBody{encode: func() ([]byte, error) { return nil, errEncode }}},
		{"nil body function", &requestBody{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			getBody, length, err := tc.body.prepare()
			if err == nil {
				t.Fatal("prepare returned no error")
			}

			if getBody != nil || length != 0 {
				t.Errorf("prepare = (GetBody set %v, length %d), want (nil, 0) with the error", getBody != nil, length)
			}
		})
	}
}

func TestRequestResendProducesTheSameURL(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, WithBaseURL("https://api.example.com"))

	base := c.Get("/x?fixed=0").Query("a", "1").Query("b", "2")
	left := base.Query("c", "left")
	right := base.Query("c", "right")

	for name, tc := range map[string]struct {
		r    *Request
		want string
	}{
		"base":  {base, "fixed=0&a=1&b=2"},
		"left":  {left, "fixed=0&a=1&b=2&c=left"},
		"right": {right, "fixed=0&a=1&b=2&c=right"},
	} {
		first := sendOK(t, tc.r).URL.String()
		second := sendOK(t, tc.r).URL.String()

		if first != second {
			t.Errorf("%s: resend URL = %q, first send %q", name, second, first)
		}

		if got := sendOK(t, tc.r).URL.RawQuery; got != tc.want {
			t.Errorf("%s: query = %q, want %q", name, got, tc.want)
		}
	}
}

func BenchmarkRequestResend(b *testing.B) {
	c, err := New(WithEngine(&wireRecorder{}), WithBaseURL("https://api.example.com"))
	if err != nil {
		b.Fatalf("New: %v", err)
	}

	r := c.Get("/x")
	for i := range 200 {
		r = r.Query("k"+strconv.Itoa(i%7), strconv.Itoa(i))
	}

	b.ReportAllocs()

	for b.Loop() {
		resp, _, err := r.send(context.Background())
		if err != nil {
			b.Fatalf("send: %v", err)
		}

		_ = resp.Body.Close()
	}
}
