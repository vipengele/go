package httpclient

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

// breakerConfig opens a breaker once two calls of the last two have failed.
func breakerConfig() resilience.CircuitConfig {
	return resilience.CircuitConfig{
		FailureRate:   1,
		WindowCalls:   2,
		MinCalls:      2,
		OpenFor:       time.Minute,
		HalfOpenCalls: 1,
	}
}

// newBreaker returns a breaker named "api" of cfg on a manual clock.
func newBreaker(t *testing.T, cfg resilience.CircuitConfig) *resilience.CircuitBreaker {
	t.Helper()

	b, err := resilience.NewCircuitBreaker("api", cfg, resilience.WithClock(clocktest.New(retryStart())))
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// breakerChain returns engine behind the circuit-breaker Filter of p and filters.
func breakerChain(t *testing.T, p resilience.Policy, engine Transport, filters ...Filter) Transport {
	t.Helper()

	f, err := CircuitBreakerFilter(p)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := NewChain(engine, append([]Filter{f}, filters...)...)
	if err != nil {
		t.Fatal(err)
	}

	return tr
}

func TestCircuitBreakerFilterNameAndOrder(t *testing.T) {
	t.Parallel()

	f, err := CircuitBreakerFilter(newBreaker(t, breakerConfig()))
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "api/circuit-breaker" || f.Order() != OrderCircuitBreaker {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "api/circuit-breaker", OrderCircuitBreaker)
	}
}

func TestCircuitBreakerFilterRefusesANilOrOtherPolicy(t *testing.T) {
	t.Parallel()

	limiter, err := resilience.NewRateLimiter("api", resilience.RateLimitConfig{Permits: 1, Period: time.Second})
	if err != nil {
		t.Fatal(err)
	}

	for name, p := range map[string]resilience.Policy{
		"nil":       nil,
		"typed nil": (*resilience.CircuitBreaker)(nil),
		"limiter":   limiter,
	} {
		var cfgErr *ConfigError
		if _, err := CircuitBreakerFilter(p); !errors.As(err, &cfgErr) {
			t.Errorf("%s: err = %v; want a *ConfigError", name, err)
		}
	}
}

func TestCircuitBreakerFilterOpensOnFailedStatusesAndRefuses(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusTooManyRequests, ""))

	tr := breakerChain(t, newBreaker(t, breakerConfig()), engine)

	for range 2 {
		resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		if err != nil {
			t.Fatal(err)
		}

		_ = resp.Body.Close()
	}

	body := &closeTrackedBody{Reader: strings.NewReader("x")}
	resp, err := tr.RoundTrip(newRetryRequest(t, WithAttributes(t.Context()), http.MethodPut, body))

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonCircuitOpen || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want a circuit-open refusal", resp, err)
	}

	if engine.Calls() != 2 || !body.closed.Load() {
		t.Errorf("calls %d, body closed %t; want 2, true", engine.Calls(), body.closed.Load())
	}
}

func TestCircuitBreakerFilterReturnsAFailedResponseUnchanged(t *testing.T) {
	t.Parallel()

	body := &closeTrackedBody{Reader: strings.NewReader("down")}
	want := &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: body}
	engine := TransportFunc(func(*http.Request) (*http.Response, error) { return want, nil })

	resp, err := breakerChain(t, newBreaker(t, breakerConfig()), engine).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil || resp != want {
		t.Fatalf("RoundTrip = %v, %v; want the engine's response", resp, err)
	}

	if body.closed.Load() {
		t.Error("the response body was closed")
	}

	if b, _ := body.Reader.(*strings.Reader); b.Len() != len("down") {
		t.Errorf("%d bytes left unread; want %d", b.Len(), len("down"))
	}
}

func TestCircuitBreakerFilterReturnsATransportErrorAndCountsIt(t *testing.T) {
	t.Parallel()

	boom := errors.New("connection reset")
	engine := httpclienttest.New(t, httpclienttest.Fail(boom), httpclienttest.Fail(boom))
	b := newBreaker(t, breakerConfig())
	tr := breakerChain(t, b, engine)

	for range 2 {
		resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		if !errors.Is(err, boom) || resp != nil {
			t.Errorf("RoundTrip = %v, %v; want %v", resp, err, boom)
		}
	}

	if s := b.State(); s != resilience.StateOpen {
		t.Errorf("State = %s; want open", s)
	}
}

func TestCircuitBreakerFilterDoesNotCountACallerCancellationInFlight(t *testing.T) {
	t.Parallel()

	b := newBreaker(t, breakerConfig())
	tr := breakerChain(t, b, NewEngine(RedirectPolicy{}))
	userLeft := errors.New("user left")

	for range 2 {
		checkCancelledBy(t, cancelInFlight(t, tr, userLeft), userLeft)
	}

	if s := b.State(); s != resilience.StateClosed {
		t.Errorf("State = %s; want closed after cancelled requests", s)
	}
}

// An outer timeout on a clock other than the system's cancels the request's context with its refusal
// as the cause.
func TestCircuitBreakerFilterCountsAnOuterTimeoutInFlight(t *testing.T) {
	t.Parallel()

	b := newBreaker(t, breakerConfig())
	tr := breakerChain(t, b, NewEngine(RedirectPolicy{}))
	timedOut := resilience.NewRefusal("outer", resilience.ReasonTimeout)

	for range 2 {
		var refusal *resilience.RefusalError
		if err := cancelInFlight(t, tr, timedOut); !errors.As(err, &refusal) || errors.Is(err, context.Canceled) {
			t.Errorf("err = %v; want the timeout refusal alone", err)
		}
	}

	if s := b.State(); s != resilience.StateOpen {
		t.Errorf("State = %s; want open after two timeouts", s)
	}
}

// A context cancelled with another request's refusal as its cause, as an errgroup cancels one, is
// still a cancellation: it says nothing about the host this request was sent to.
func TestCircuitBreakerFilterDoesNotCountACancellationCausedByARefusal(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())

	b, err := resilience.NewCircuitBreaker("api", breakerConfig(), resilience.WithClock(clk))
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		_ = b.Do(t.Context(), func(context.Context) error { return errors.New("down") })
	}

	clk.Advance(breakerConfig().OpenFor)

	tr := breakerChain(t, b, NewEngine(RedirectPolicy{}))
	sibling := resilience.NewRefusal("other", resilience.ReasonCircuitOpen)

	var refusal *resilience.RefusalError

	err = cancelInFlight(t, tr, sibling)
	if !errors.Is(err, context.Canceled) || !errors.As(err, &refusal) || refusal != sibling {
		t.Errorf("err = %v; want one matching context.Canceled and carrying %v", err, sibling)
	}

	if s := b.State(); s != resilience.StateHalfOpen {
		t.Errorf("State = %s; want half-open after a cancelled trial", s)
	}
}

func TestCircuitBreakerFilterRecordsTheStateForAnOuterFilter(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusBadGateway, ""),
		httpclienttest.Respond(http.StatusBadGateway, ""))

	var (
		got resilience.State
		ok  bool
	)

	outer := NewFilter("observe", OrderObservability, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(req)
			got, ok = CircuitState(AttributesFrom(req.Context()))

			return resp, err
		})
	})

	tr := breakerChain(t, newBreaker(t, breakerConfig()), engine, outer)

	for _, want := range []resilience.State{resilience.StateClosed, resilience.StateOpen} {
		resp, err := tr.RoundTrip(newRetryRequest(t, WithAttributes(t.Context()), http.MethodGet, nil))
		if err != nil {
			t.Fatal(err)
		}

		_ = resp.Body.Close()

		if !ok || got != want {
			t.Errorf("CircuitState = %s, %t; want %s, true", got, ok, want)
		}
	}
}

func TestCircuitBreakerFilterDoesNotCountLocalRefusals(t *testing.T) {
	t.Parallel()

	b := newBreaker(t, resilience.CircuitConfig{
		FailureRate: 0.5, WindowCalls: 4, MinCalls: 1, OpenFor: time.Minute, HalfOpenCalls: 1,
	})

	limiter, err := resilience.NewRateLimiter("limit", resilience.RateLimitConfig{Permits: 1, Period: time.Hour},
		resilience.WithClock(clocktest.New(retryStart())))
	if err != nil {
		t.Fatal(err)
	}

	bulkhead, err := resilience.NewBulkhead("bulk", resilience.BulkheadConfig{MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}

	limit, err := RateLimiterFilter(limiter)
	if err != nil {
		t.Fatal(err)
	}

	bulk := NewFilter("bulk", OrderBulkhead, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			if err := bulkhead.Do(req.Context(), func(context.Context) error { return nil }); err != nil {
				closeRequestBody(req)

				return nil, err
			}

			return next.RoundTrip(req)
		})
	})

	release, err := bulkhead.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	engine := httpclienttest.New(t)
	tr := breakerChain(t, b, engine, limit, bulk)

	reasons := map[resilience.Reason]int{}

	for range 3 {
		resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))

		var refusal *resilience.RefusalError
		if !errors.As(err, &refusal) || resp != nil {
			t.Fatalf("RoundTrip = %v, %v; want a refusal", resp, err)
		}

		reasons[refusal.Reason]++
	}

	if reasons[resilience.ReasonBulkheadFull] != 1 || reasons[resilience.ReasonRateLimit] != 2 {
		t.Errorf("refusals = %v; want one bulkhead full and two rate limit", reasons)
	}

	if s := b.State(); s != resilience.StateClosed {
		t.Errorf("State = %s; want closed", s)
	}
}

// breakerSet returns a policy set whose circuit breakers take breakerConfig.
func breakerSet(t *testing.T) *resilience.PolicySet {
	t.Helper()

	set, err := resilience.NewPolicySet(
		resilience.WithSetClock(clocktest.New(retryStart())),
		resilience.WithKindDefaults(func(c *resilience.CircuitConfig) { *c = breakerConfig() }))
	if err != nil {
		t.Fatal(err)
	}

	return set
}

func TestCircuitBreakerFilterByRefusesANilSetOrNamer(t *testing.T) {
	t.Parallel()

	namer := func(*http.Request) string { return "api" }

	var cfgErr *ConfigError
	if _, err := CircuitBreakerFilterBy(nil, namer); !errors.As(err, &cfgErr) {
		t.Errorf("nil set: err = %v; want a *ConfigError", err)
	}

	if _, err := CircuitBreakerFilterBy(breakerSet(t), nil); !errors.As(err, &cfgErr) {
		t.Errorf("nil namer: err = %v; want a *ConfigError", err)
	}
}

func TestCircuitBreakerFilterByBreaksThroughTheNamedPolicy(t *testing.T) {
	t.Parallel()

	set := breakerSet(t)
	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusServiceUnavailable, ""))

	f, err := CircuitBreakerFilterBy(set, func(*http.Request) string { return "api" })
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "circuit-breaker" || f.Order() != OrderCircuitBreaker {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "circuit-breaker", OrderCircuitBreaker)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		if err != nil {
			t.Fatal(err)
		}

		_ = resp.Body.Close()
	}

	p, err := resilience.Get[resilience.CircuitConfig](set, "api")
	if err != nil {
		t.Fatal(err)
	}

	if s := p.(*resilience.CircuitBreaker).State(); s != resilience.StateOpen {
		t.Errorf("State = %s; want open", s)
	}
}

func TestCircuitBreakerFilterByFailsARequestWithAnEmptyName(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t)

	f, err := CircuitBreakerFilterBy(breakerSet(t), func(*http.Request) string { return "" })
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

func TestCircuitBreakerFilterFailsATransportReturningNeitherResponseNorError(t *testing.T) {
	t.Parallel()

	engine := TransportFunc(func(*http.Request) (*http.Response, error) { return nil, nil })
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := breakerChain(t, newBreaker(t, breakerConfig()), engine).RoundTrip(req)
	if resp != nil || err == nil {
		t.Errorf("got response %v and error %v; want a nil response and an error", resp, err)
	}
}
