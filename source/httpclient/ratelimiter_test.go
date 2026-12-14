package httpclient

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

// newLimiter returns a limiter named "api" of one permit an hour, which never waits, on a manual
// clock.
func newLimiter(t *testing.T) *resilience.RateLimiter {
	t.Helper()

	l, err := resilience.NewRateLimiter("api", resilience.RateLimitConfig{Permits: 1, Period: time.Hour},
		resilience.WithClock(clocktest.New(retryStart())))
	if err != nil {
		t.Fatal(err)
	}

	return l
}

// limiterChain returns engine behind the rate-limiter Filter of p.
func limiterChain(t *testing.T, p resilience.Policy, engine Transport) Transport {
	t.Helper()

	f, err := RateLimiterFilter(p)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	return tr
}

func TestRateLimiterFilterNameAndOrder(t *testing.T) {
	t.Parallel()

	f, err := RateLimiterFilter(newLimiter(t))
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "api/rate-limiter" || f.Order() != OrderRateLimiter {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "api/rate-limiter", OrderRateLimiter)
	}
}

func TestRateLimiterFilterRefusesANilOrOtherPolicy(t *testing.T) {
	t.Parallel()

	for name, p := range map[string]resilience.Policy{
		"nil":       nil,
		"typed nil": (*resilience.RateLimiter)(nil),
		"breaker":   newBreaker(t, breakerConfig()),
	} {
		var cfgErr *ConfigError
		if _, err := RateLimiterFilter(p); !errors.As(err, &cfgErr) {
			t.Errorf("%s: err = %v; want a *ConfigError", name, err)
		}
	}
}

func TestRateLimiterFilterRefusesOverTheLimit(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, ""))
	tr := limiterChain(t, newLimiter(t), engine)

	resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	body := &closeTrackedBody{Reader: strings.NewReader("x")}
	resp, err = tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodPut, body))

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonRateLimit || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want a rate-limit refusal", resp, err)
	}

	if engine.Calls() != 1 || !body.closed.Load() {
		t.Errorf("calls %d, body closed %t; want 1, true", engine.Calls(), body.closed.Load())
	}
}

func TestRateLimiterFilterReturnsAFailedResponseUnchanged(t *testing.T) {
	t.Parallel()

	body := &closeTrackedBody{Reader: strings.NewReader("down")}
	want := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: body}
	engine := TransportFunc(func(*http.Request) (*http.Response, error) { return want, nil })

	resp, err := limiterChain(t, newLimiter(t), engine).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil || resp != want {
		t.Fatalf("RoundTrip = %v, %v; want the engine's response", resp, err)
	}

	if body.closed.Load() {
		t.Error("the response body was closed")
	}
}

func TestRateLimiterFilterReturnsATransportError(t *testing.T) {
	t.Parallel()

	boom := errors.New("connection reset")
	engine := httpclienttest.New(t, httpclienttest.Fail(boom))

	resp, err := limiterChain(t, newLimiter(t), engine).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if !errors.Is(err, boom) || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want %v", resp, err, boom)
	}
}

// limiterSet returns a policy set whose rate limiters allow one permit an hour.
func limiterSet(t *testing.T) *resilience.PolicySet {
	t.Helper()

	set, err := resilience.NewPolicySet(
		resilience.WithSetClock(clocktest.New(retryStart())),
		resilience.WithKindDefaults(func(c *resilience.RateLimitConfig) {
			*c = resilience.RateLimitConfig{Permits: 1, Period: time.Hour}
		}))
	if err != nil {
		t.Fatal(err)
	}

	return set
}

func TestRateLimiterFilterByRefusesANilSetOrNamer(t *testing.T) {
	t.Parallel()

	namer := func(*http.Request) string { return "api" }

	var cfgErr *ConfigError
	if _, err := RateLimiterFilterBy(nil, namer); !errors.As(err, &cfgErr) {
		t.Errorf("nil set: err = %v; want a *ConfigError", err)
	}

	if _, err := RateLimiterFilterBy(limiterSet(t), nil); !errors.As(err, &cfgErr) {
		t.Errorf("nil namer: err = %v; want a *ConfigError", err)
	}
}

func TestRateLimiterFilterByLimitsThroughTheNamedPolicy(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, ""))

	f, err := RateLimiterFilterBy(limiterSet(t), func(*http.Request) string { return "api" })
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "rate-limiter" || f.Order() != OrderRateLimiter {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "rate-limiter", OrderRateLimiter)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	var refusal *resilience.RefusalError
	if _, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil)); !errors.As(err, &refusal) {
		t.Errorf("second call: err = %v; want a refusal", err)
	}
}

func TestRateLimiterFilterByFailsARequestWithAnEmptyName(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t)

	f, err := RateLimiterFilterBy(limiterSet(t), func(*http.Request) string { return "" })
	if err != nil {
		t.Fatal(err)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	body := &closeTrackedBody{Reader: strings.NewReader("x")}

	resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodPut, body))

	var cfgErr *resilience.ConfigError
	if !errors.As(err, &cfgErr) || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want a *resilience.ConfigError", resp, err)
	}

	if engine.Calls() != 0 || !body.closed.Load() {
		t.Errorf("calls %d, body closed %t; want 0, true", engine.Calls(), body.closed.Load())
	}
}
