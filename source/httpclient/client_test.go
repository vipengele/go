package httpclient

import (
	"errors"
	"net/http"
	"testing"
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
