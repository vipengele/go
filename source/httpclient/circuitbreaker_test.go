package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// The policy of a retry Filter ends an attempt by cancelling its context, which on any clock reads as
// a cancellation beneath the Filter, though the timeout is the host's failure.
func TestCircuitBreakerFilterCountsATimeoutComposedIntoTheRetryPolicy(t *testing.T) {
	t.Parallel()

	for _, system := range []bool{true, false} {
		t.Run(fmt.Sprintf("system clock %t", system), func(t *testing.T) {
			t.Parallel()

			h, retry := newRetryHarness(t, 2, 0)

			var opts []resilience.Option
			if !system {
				opts = append(opts, resilience.WithClock(h.clock))
			}

			timeout, err := resilience.NewTimeout("api", 50*time.Millisecond, opts...)
			if err != nil {
				t.Fatal(err)
			}

			composed, err := resilience.Compose(retry, timeout)
			if err != nil {
				t.Fatal(err)
			}

			retrying, err := RetryFilter(composed)
			if err != nil {
				t.Fatal(err)
			}

			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
			}))
			defer srv.Close()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
			if err != nil {
				t.Fatal(err)
			}

			b := newBreaker(t, breakerConfig())

			resp, err := h.roundTrip(breakerChain(t, b, NewEngine(RedirectPolicy{}), retrying), req, time.Second)
			if refusal, ok := err.(*resilience.RefusalError); !ok || refusal.Reason != resilience.ReasonTimeout || resp != nil {
				t.Errorf("RoundTrip = %v, %v; want the timeout refusal itself", resp, err)
			}

			if s := b.State(); s != resilience.StateOpen {
				t.Errorf("State = %s; want open after two timeouts", s)
			}
		})
	}
}

// A context cancelled with another request's refusal as its cause, as an errgroup cancels one, is
// still a cancellation: it says nothing about the host this request was sent to.
func TestCircuitBreakerFilterDoesNotCountACancellationCausedByARefusal(t *testing.T) {
	t.Parallel()

	for _, reason := range []resilience.Reason{resilience.ReasonCircuitOpen, resilience.ReasonTimeout} {
		for _, state := range []resilience.State{resilience.StateClosed, resilience.StateHalfOpen} {
			t.Run(fmt.Sprintf("%s, %s", reason, state), func(t *testing.T) {
				t.Parallel()

				clk := clocktest.New(retryStart())

				b, err := resilience.NewCircuitBreaker("api", breakerConfig(), resilience.WithClock(clk))
				if err != nil {
					t.Fatal(err)
				}

				if state == resilience.StateHalfOpen {
					for range 2 {
						_ = b.Do(t.Context(), func(context.Context) error { return errors.New("down") })
					}

					clk.Advance(breakerConfig().OpenFor)
				}

				tr := breakerChain(t, b, NewEngine(RedirectPolicy{}))
				sibling := resilience.NewRefusal("other", reason)

				// As many cancelled requests as a closed breaker needs to open, were they counted.
				for range 2 {
					var refusal *resilience.RefusalError

					err := cancelInFlight(t, tr, sibling)
					if !errors.Is(err, context.Canceled) || !errors.As(err, &refusal) || refusal != sibling {
						t.Errorf("err = %v; want one matching context.Canceled and carrying %v", err, sibling)
					}
				}

				if s := b.State(); s != state {
					t.Errorf("State = %s; want %s after cancelled requests", s, state)
				}
			})
		}
	}
}

// The Engine replaces a cause whose text quotes what a server sent, so the error of a cancelled send
// carries the end of its context and not the cause.
func TestCircuitBreakerFilterDoesNotCountACancellationWhoseCauseIsRedacted(t *testing.T) {
	t.Parallel()

	const marker = "secret-sibling-marker"

	for name, sibling := range map[string]error{
		"redacted sibling error": &url.Error{Op: "Get", URL: "https://example.test/" + marker, Err: errors.New(goAwayText)},
		"unredacted GOAWAY":      errors.New("http2: server sent GOAWAY and closed the connection; debug=" + marker),
	} {
		for _, state := range []resilience.State{resilience.StateClosed, resilience.StateHalfOpen} {
			t.Run(fmt.Sprintf("%s, %s", name, state), func(t *testing.T) {
				t.Parallel()

				clk := clocktest.New(retryStart())

				b, err := resilience.NewCircuitBreaker("api", breakerConfig(), resilience.WithClock(clk))
				if err != nil {
					t.Fatal(err)
				}

				if state == resilience.StateHalfOpen {
					for range 2 {
						_ = b.Do(t.Context(), func(context.Context) error { return errors.New("down") })
					}

					clk.Advance(breakerConfig().OpenFor)
				}

				tr := breakerChain(t, b, NewEngine(RedirectPolicy{}))

				// As many cancelled requests as a closed breaker needs to open, were they counted.
				for range 2 {
					err := cancelInFlight(t, tr, sibling)
					if !errors.Is(err, context.Canceled) || !strings.HasSuffix(err.Error(), goAwayText) {
						t.Errorf("err = %v; want one matching context.Canceled and ending with %q", err, goAwayText)
					}

					checkRedactedChain(t, err, marker)
				}

				if s := b.State(); s != state {
					t.Errorf("State = %s; want %s after cancelled requests", s, state)
				}
			})
		}
	}
}

// A timeout's refusal quotes the policy's name, so a name can make the Engine replace its text. The
// attempt stays the host's failure.
func TestCircuitBreakerFilterCountsATimeoutWhoseRefusalIsRedacted(t *testing.T) {
	t.Parallel()

	h, retry := newRetryHarness(t, 2, 0)

	timeout, err := resilience.NewTimeout("server sent GOAWAY and closed the connection", 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	composed, err := resilience.Compose(retry, timeout)
	if err != nil {
		t.Fatal(err)
	}

	retrying, err := RetryFilter(composed)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	engine := NewEngine(RedirectPolicy{})
	observed := TransportFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := engine.RoundTrip(req)
		if err == nil || !strings.HasSuffix(err.Error(), goAwayText) || errors.Is(err, context.Canceled) {
			t.Errorf("Engine error = %v; want the replaced text, not matching context.Canceled", err)
		}

		return resp, err
	})

	b := newBreaker(t, breakerConfig())

	resp, err := h.roundTrip(breakerChain(t, b, observed, retrying), req, time.Second)
	if refusal, ok := err.(*resilience.RefusalError); !ok || refusal.Reason != resilience.ReasonTimeout || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want the timeout refusal itself", resp, err)
	}

	if s := b.State(); s != resilience.StateOpen {
		t.Errorf("State = %s; want open after two timeouts", s)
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
