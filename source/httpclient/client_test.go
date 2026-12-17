package httpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

type closableEngine struct {
	closed int
}

func (e *closableEngine) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unused")
}

func (e *closableEngine) CloseIdleConnections() {
	e.closed++
}

func okEngine() Transport {
	return TransportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
}

func TestNewRefusesBaseURL(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]string{
		"relative":    "/api",
		"no scheme":   "example.com/api",
		"unparsable":  "http://[::1",
		"no host":     "http:///api",
		"ftp":         "ftp://example.com",
		"userinfo":    "https://user:pw@example.com",
		"query":       "https://example.com/?a=b",
		"empty query": "https://example.com/?",
		"fragment":    "https://example.com/#x",
		"empty frag":  "https://example.com/#",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := New(WithBaseURL(raw), WithEngine(okEngine()))

			var ce *ConfigError
			if !errors.As(err, &ce) || ce.Field != "BaseURL" {
				t.Fatalf("New(%q) error = %v, want *ConfigError for BaseURL", raw, err)
			}
		})
	}
}

func TestNewBaseURL(t *testing.T) {
	t.Parallel()

	c, err := New(WithEngine(okEngine()))
	if err != nil || c.baseURL != nil {
		t.Fatalf("empty base: client baseURL = %v, err = %v", c.baseURL, err)
	}

	c, err = New(WithBaseURL("https://example.com/api"), WithEngine(okEngine()))
	if err != nil || c.baseURL.String() != "https://example.com/api" {
		t.Fatalf("base = %v, err = %v", c.baseURL, err)
	}
}

func TestNewNilEngineAndFilter(t *testing.T) {
	t.Parallel()

	var ce *ConfigError

	if _, err := New(WithEngine(nil)); !errors.As(err, &ce) || ce.Field != "Engine" {
		t.Errorf("nil engine error = %v, want *ConfigError for Engine", err)
	}

	if _, err := New(WithEngine(okEngine()), WithFilter(nil)); !errors.As(err, &ce) || ce.Field != "Filter" {
		t.Errorf("nil filter error = %v, want *ConfigError for Filter", err)
	}
}

func TestNewDefaultEngine(t *testing.T) {
	t.Parallel()

	c, err := New()
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := c.transport.(*Engine); !ok {
		t.Errorf("transport = %T, want *Engine", c.transport)
	}
}

func TestWithLeavesOriginalUnchanged(t *testing.T) {
	t.Parallel()

	engine := &closableEngine{}
	orig, err := New(
		WithBaseURL("https://a.example"),
		WithHeader("X-One", "1"),
		WithFilter(NewFilter("f", OrderAuth, func(next Transport) Transport { return next })),
		WithEngine(engine),
	)
	if err != nil {
		t.Fatal(err)
	}

	cp, err := orig.With(
		WithBaseURL("https://b.example"),
		WithHeader("X-One", "2"),
		WithHeader("X-Two", "2"),
		WithFilter(NewFilter("g", OrderRetry, func(next Transport) Transport { return next })),
		WithMaxResponseBytes(5),
	)
	if err != nil {
		t.Fatal(err)
	}

	if got := orig.baseURL.Host; got != "a.example" {
		t.Errorf("original base host = %q", got)
	}

	if got := orig.header.Get("X-One"); got != "1" {
		t.Errorf("original X-One = %q", got)
	}

	if got := orig.header.Get("X-Two"); got != "" {
		t.Errorf("original X-Two = %q", got)
	}

	if got := len(orig.cfg.chain.filters); got != 1 {
		t.Errorf("original filters = %d, want 1", got)
	}

	if orig.maxResponseBytes != defaultMaxResponseBytes {
		t.Errorf("original cap = %d", orig.maxResponseBytes)
	}

	if cp.baseURL.Host != "b.example" || cp.header.Get("X-One") != "2" || cp.maxResponseBytes != 5 {
		t.Errorf("copy not changed: %v %v %d", cp.baseURL, cp.header, cp.maxResponseBytes)
	}

	if cp.cfg.engine != orig.cfg.engine {
		t.Errorf("copy does not share the engine")
	}
}

func TestCloseIdleConnections(t *testing.T) {
	t.Parallel()

	engine := &closableEngine{}

	c, err := New(WithEngine(engine))
	if err != nil {
		t.Fatal(err)
	}

	c.CloseIdleConnections()

	if engine.closed != 1 {
		t.Errorf("closed = %d, want 1", engine.closed)
	}

	plain, err := New(WithEngine(okEngine()))
	if err != nil {
		t.Fatal(err)
	}

	plain.CloseIdleConnections()
}

func TestWithFilters(t *testing.T) {
	t.Parallel()

	noop := func(next Transport) Transport { return next }

	c, err := New(WithEngine(okEngine()), WithFilter(NewFilter("a", OrderAuth, noop)))
	if err != nil {
		t.Fatal(err)
	}

	_, err = c.With(WithFilter(NewFilter("b", OrderAuth, noop)))

	var de *DuplicateOrderError
	if !errors.As(err, &de) {
		t.Fatalf("error = %v, want *DuplicateOrderError", err)
	}

	cp, err := c.With(WithFilter(NewFilter("a", OrderRetry, noop)))
	if err != nil {
		t.Fatal(err)
	}

	if got := len(cp.cfg.chain.filters); got != 1 || cp.cfg.chain.filters[0].Order() != OrderRetry {
		t.Errorf("same-name filter not replaced: %d filters", got)
	}
}

func TestResponseCaps(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                  string
		opts                  []Option
		wantBody, wantErrBody int64
	}{
		{"defaults", nil, 10 << 20, 64 << 10},
		{"zero is default", []Option{WithMaxResponseBytes(0), WithMaxResponseErrorBytes(0)}, 10 << 20, 64 << 10},
		{"negative disables", []Option{WithMaxResponseBytes(-5), WithMaxResponseErrorBytes(-1)}, -1, -1},
		{"explicit", []Option{WithMaxResponseBytes(7), WithMaxResponseErrorBytes(3)}, 7, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c, err := New(append(tc.opts, WithEngine(okEngine()))...)
			if err != nil {
				t.Fatal(err)
			}

			if c.maxResponseBytes != tc.wantBody || c.maxResponseErrorBytes != tc.wantErrBody {
				t.Errorf("caps = %d, %d; want %d, %d",
					c.maxResponseBytes, c.maxResponseErrorBytes, tc.wantBody, tc.wantErrBody)
			}
		})
	}
}

func TestOptionErrorFailsNewAndWith(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	failing := func(c *config) { c.errs = append(c.errs, boom, errors.New("second")) }

	if c, err := New(failing, WithEngine(okEngine())); c != nil || !errors.Is(err, boom) {
		t.Errorf("New = %v, %v; want nil, boom", c, err)
	}

	base, err := New(WithEngine(okEngine()))
	if err != nil {
		t.Fatal(err)
	}

	if c, err := base.With(failing); c != nil || !errors.Is(err, boom) {
		t.Errorf("With = %v, %v; want nil, boom", c, err)
	}

	if _, err := base.With(); err != nil {
		t.Errorf("With after a failed With = %v; want nil", err)
	}
}

func TestClientRoundTripIsATransport(t *testing.T) {
	t.Parallel()

	var (
		_ Transport         = (*Client)(nil)
		_ http.RoundTripper = (*Client)(nil)
	)
}

func TestClientRoundTripRunsFiltersInOrder(t *testing.T) {
	t.Parallel()

	var order []string

	mark := func(name string, o int) Option {
		return WithFilter(NewFilter(name, o, func(next Transport) Transport {
			return TransportFunc(func(req *http.Request) (*http.Response, error) {
				order = append(order, name)

				return next.RoundTrip(req)
			})
		}))
	}

	engine := TransportFunc(func(*http.Request) (*http.Response, error) {
		order = append(order, "engine")

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})

	c, err := New(WithEngine(engine), mark("inner", OrderTimeout), mark("outer", OrderAuth))
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.test/x", nil)

	resp, err := c.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if got := strings.Join(order, ","); got != "outer,inner,engine" {
		t.Errorf("order = %s, want outer,inner,engine", got)
	}
}

func TestClientRoundTripRetriesOnlyIdempotent(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		mark      bool
		wantCalls int
	}{
		"marked":   {true, 2},
		"unmarked": {false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			steps := []httpclienttest.Step{httpclienttest.Respond(http.StatusServiceUnavailable, "")}
			if tc.mark {
				steps = append(steps, httpclienttest.Respond(http.StatusOK, "ok"))
			}

			engine := httpclienttest.New(t, steps...)

			b, err := resilience.FixedBackoff(time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}

			p, err := resilience.NewRetry("api", resilience.RetryConfig{MaxAttempts: 2, Backoff: b})
			if err != nil {
				t.Fatal(err)
			}

			f, err := RetryFilter(p)
			if err != nil {
				t.Fatal(err)
			}

			c, err := New(WithEngine(engine), WithFilter(f))
			if err != nil {
				t.Fatal(err)
			}

			ctx := WithAttributes(t.Context())
			if tc.mark {
				Idempotent().Set(AttributesFrom(ctx), true)
			}

			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.test/x", nil)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := c.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			_ = resp.Body.Close()

			if got := engine.Calls(); got != tc.wantCalls {
				t.Errorf("calls = %d, want %d", got, tc.wantCalls)
			}
		})
	}
}

func TestClientRoundTripAppliesNoClientConfiguration(t *testing.T) {
	t.Parallel()

	body := newTrackedBody("payload")

	var seen *http.Request

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		seen = req

		return &http.Response{StatusCode: http.StatusNotFound, Body: body}, nil
	})

	c, err := New(
		WithEngine(engine),
		WithBaseURL("https://base.test/api"),
		WithHeader("X-Default", "1"),
		WithMaxResponseBytes(1),
		WithMaxResponseErrorBytes(1),
	)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://other.test/x", nil)
	before := req.Clone(t.Context())

	resp, err := c.RoundTrip(req)
	if err != nil {
		t.Fatalf("error = %v, want none for a 404", err)
	}

	if resp.StatusCode != http.StatusNotFound || resp.Body != body {
		t.Errorf("response = %d with body %v, want the engine's 404 and body", resp.StatusCode, resp.Body)
	}

	if body.read.Load() != 0 || body.closed.Load() {
		t.Errorf("body read %d bytes, closed %t; want neither", body.read.Load(), body.closed.Load())
	}

	if seen.URL.String() != "http://other.test/x" || seen.Header.Get("X-Default") != "" {
		t.Errorf("engine saw %s with headers %v; base URL or default header applied", seen.URL, seen.Header)
	}

	if req.URL.String() != before.URL.String() || len(req.Header) != 0 || !reflect.DeepEqual(req.Header, before.Header) {
		t.Errorf("request modified: %v", req.Header)
	}
}

func TestClientRoundTripEndsOnCancelledContext(t *testing.T) {
	t.Parallel()

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()

		return nil, req.Context().Err()
	})

	c, err := New(WithEngine(engine))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/x", nil)

	resp, err := c.RoundTrip(req)
	if !errors.Is(err, context.Canceled) || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want nil response and context.Canceled", resp, err)
	}
}

func TestClientRoundTripFailsAnEngineReturningNeitherResponseNorError(t *testing.T) {
	t.Parallel()

	c, err := New(WithEngine(TransportFunc(func(*http.Request) (*http.Response, error) { return nil, nil })))
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.test/x", nil)

	resp, err := c.RoundTrip(req)
	if resp != nil || err == nil || err.Error() != errNilResponse().Error() {
		t.Errorf("RoundTrip = %v, %v; want a nil response and the nil-response error", resp, err)
	}
}

func TestClientRoundTripBindsAnOAuth2FilterToTheBaseURL(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	f, err := OAuth2(src, WithOAuth2Clock(clk))
	if err != nil {
		t.Fatal(err)
	}

	wire := httpclienttest.New(t, httpclienttest.Respond(200, ""))

	c, err := New(WithBaseURL(authOrigin+"/api"), WithEngine(wire), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, authOrigin+"/x", nil)

	resp, err := c.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip error = %v, want none", err)
	}

	_ = resp.Body.Close()

	assertSent(t, wire, "Bearer tok-1")
}

func TestClientRoundTripReplacesTheBaseURLOfAnEnclosingClient(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	f, err := OAuth2(src, WithOAuth2Clock(clk))
	if err != nil {
		t.Fatal(err)
	}

	wire := httpclienttest.New(t, httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

	inner, err := New(WithBaseURL(authOrigin), WithEngine(wire), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	outer, err := New(WithBaseURL("https://outer.test"), WithEngine(inner))
	if err != nil {
		t.Fatal(err)
	}

	if err := outer.Get("/b").Do(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := inner.Get("/a").Do(t.Context()); err != nil {
		t.Fatal(err)
	}

	assertSent(t, wire, "", "Bearer tok-1")
}

// blockingDuplexBody is the body of a 101 Switching Protocols response: Read blocks until Close.
type blockingDuplexBody struct {
	done chan struct{}
	once sync.Once
}

func (b *blockingDuplexBody) Read([]byte) (int, error) {
	<-b.done

	return 0, io.EOF
}

func (b *blockingDuplexBody) Write(p []byte) (int, error) { return len(p), nil }

func (b *blockingDuplexBody) Close() error {
	b.once.Do(func() { close(b.done) })

	return nil
}

func TestClientRoundTripClosesAnUpgradedBodyWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	body := &blockingDuplexBody{done: make(chan struct{})}

	c, err := New(WithEngine(switchingProtocols(body)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}

	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		t.Fatalf("body %T is not an io.ReadWriteCloser", resp.Body)
	}

	read := make(chan struct{})

	go func() {
		defer close(read)

		_, _ = rwc.Read(make([]byte, 1))
	}()

	cancel()

	select {
	case <-read:
	case <-time.After(2 * time.Second):
		t.Fatal("Read stayed blocked after the context ended")
	}
}
