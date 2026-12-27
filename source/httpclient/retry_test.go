package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

// retryStart is the time the manual clocks of the retry tests start at, on a whole second so an
// HTTP date names it exactly.
func retryStart() time.Time {
	return time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
}

// retryHarness is a retry policy on a manual clock, with the delays of its retries recorded.
type retryHarness struct {
	clock *clocktest.Manual

	mu     sync.Mutex
	delays []time.Duration
}

// newRetryHarness returns a harness and a retry policy of attempts attempts waiting backoff.
func newRetryHarness(t *testing.T, attempts int, backoff time.Duration) (*retryHarness, resilience.Policy) {
	t.Helper()

	h := &retryHarness{clock: clocktest.New(retryStart())}

	b, err := resilience.FixedBackoff(backoff)
	if err != nil {
		t.Fatal(err)
	}

	p, err := resilience.NewRetry("api", resilience.RetryConfig{MaxAttempts: attempts, Backoff: b},
		resilience.WithClock(h.clock),
		resilience.WithListener(func(e resilience.Event) {
			if e.Kind == resilience.EventRetry {
				h.mu.Lock()
				h.delays = append(h.delays, e.Delay)
				h.mu.Unlock()
			}
		}))
	if err != nil {
		t.Fatal(err)
	}

	return h, p
}

func (h *retryHarness) recordedDelays() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]time.Duration(nil), h.delays...)
}

// roundTrip sends req through tr, advancing the clock by step whenever something waits on it,
// until the call returns.
func (h *retryHarness) roundTrip(tr Transport, req *http.Request, step time.Duration) (*http.Response, error) {
	type result struct {
		resp *http.Response
		err  error
	}

	done := make(chan result, 1)

	go func() {
		resp, err := tr.RoundTrip(req)
		done <- result{resp, err}
	}()

	for {
		select {
		case r := <-done:
			return r.resp, r.err
		case <-time.After(time.Millisecond):
			if h.clock.Pending() > 0 {
				h.clock.Advance(step)
			}
		}
	}
}

// retryChain returns engine behind the retry Filter of p built with opts.
func retryChain(t *testing.T, p resilience.Policy, engine Transport, opts ...RetryOption) Transport {
	t.Helper()

	f, err := RetryFilter(p, opts...)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	return tr
}

func newRetryRequest(t *testing.T, ctx context.Context, method string, body io.Reader) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, method, "http://example.test/", body)
	if err != nil {
		t.Fatal(err)
	}

	return req
}

// closeTrackedBody is a response or request body that records whether it was closed.
type closeTrackedBody struct {
	io.Reader

	closed atomic.Bool
}

func (b *closeTrackedBody) Close() error {
	b.closed.Store(true)

	return nil
}

// closeTrackedEngine answers with statuses in turn, each response carrying headers[i] when given, and
// keeps every body it returns.
type closeTrackedEngine struct {
	statuses []int
	headers  []http.Header

	mu       sync.Mutex
	bodies   []*closeTrackedBody
	requests []*http.Request
	payloads []string
}

func (e *closeTrackedEngine) RoundTrip(req *http.Request) (*http.Response, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	var payload string

	if req.Body != nil {
		b, _ := io.ReadAll(req.Body)
		_ = req.Body.Close()
		payload = string(b)
	}

	i := len(e.bodies)
	header := http.Header{}

	if i < len(e.headers) && e.headers[i] != nil {
		header = e.headers[i]
	}

	body := &closeTrackedBody{Reader: strings.NewReader("body")}
	e.bodies = append(e.bodies, body)
	e.requests = append(e.requests, req)
	e.payloads = append(e.payloads, payload)

	return &http.Response{StatusCode: e.statuses[i], Header: header, Body: body, Request: req}, nil
}

func (e *closeTrackedEngine) closed() []bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	out := make([]bool, len(e.bodies))
	for i, b := range e.bodies {
		out[i] = b.closed.Load()
	}

	return out
}

func retryAfterHeader(v string) http.Header {
	return http.Header{"Retry-After": {v}}
}

func TestRetryFilterNameAndOrder(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)

	f, err := RetryFilter(p)
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "api/retry" || f.Order() != OrderRetry {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "api/retry", OrderRetry)
	}
}

func TestRetryFilterRefusesANilPolicy(t *testing.T) {
	t.Parallel()

	var cfgErr *ConfigError
	if _, err := RetryFilter(nil); !errors.As(err, &cfgErr) {
		t.Errorf("err = %v; want a *ConfigError", err)
	}
}

func TestRetryFilterRefusesAPolicyOfAnotherKind(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())

	timeout, err := resilience.NewTimeout("deadline", time.Second, resilience.WithClock(clk))
	if err != nil {
		t.Fatal(err)
	}

	limiter, err := resilience.NewRateLimiter("limit", resilience.RateLimitConfig{Permits: 1, Period: time.Hour},
		resilience.WithClock(clk))
	if err != nil {
		t.Fatal(err)
	}

	policies := map[string]resilience.Policy{
		"timeout":  timeout,
		"bulkhead": newBulkhead(t, clk, 1, 0),
		"breaker":  newBreaker(t, breakerConfig()),
		"limiter":  limiter,
	}

	for name, p := range policies {
		var cfgErr *ConfigError
		if _, err := RetryFilter(p); !errors.As(err, &cfgErr) {
			t.Errorf("%s: err = %v; want a *ConfigError", name, err)
		}
	}

	_, retry := newRetryHarness(t, 3, 0)
	if _, err := RetryFilter(retry); err != nil {
		t.Errorf("retry policy: err = %v; want nil", err)
	}
}

func TestRetryFilterRetriesThroughAComposeHoldingARetryPolicy(t *testing.T) {
	t.Parallel()

	_, retry := newRetryHarness(t, 3, 0)

	composed, err := resilience.Compose(newBreaker(t, breakerConfig()), retry)
	if err != nil {
		t.Fatal(err)
	}

	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusOK, "ok"))

	resp, err := retryChain(t, composed, engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK || engine.Calls() != 2 {
		t.Errorf("status %d after %d calls; want 200 after 2", resp.StatusCode, engine.Calls())
	}
}

// composeRetryTimeout returns a harness and a policy that retries attempts times, each attempt
// bounded by a timeout of d on the harness's clock.
func composeRetryTimeout(t *testing.T, attempts int, d time.Duration) (*retryHarness, resilience.Policy) {
	t.Helper()

	h, retry := newRetryHarness(t, attempts, 0)

	timeout, err := resilience.NewTimeout("api", d, resilience.WithClock(h.clock))
	if err != nil {
		t.Fatal(err)
	}

	composed, err := resilience.Compose(retry, timeout)
	if err != nil {
		t.Fatal(err)
	}

	return h, composed
}

// contextBody is a response body whose reads fail once ctx has ended.
type contextBody struct {
	io.Reader

	ctx context.Context
}

func (b *contextBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}

	return b.Reader.Read(p)
}

func (*contextBody) Close() error { return nil }

func TestRetryFilterBoundsEachAttemptByATimeoutComposedIntoThePolicy(t *testing.T) {
	t.Parallel()

	h, p := composeRetryTimeout(t, 2, time.Second)

	var calls atomic.Int32

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		<-req.Context().Done()

		return nil, req.Context().Err()
	})

	resp, err := h.roundTrip(retryChain(t, p, engine), newRetryRequest(t, t.Context(), http.MethodGet, nil), 2*time.Second)

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout || resp != nil {
		t.Fatalf("RoundTrip = %v, %v; want a timeout refusal", resp, err)
	}

	if calls.Load() != 2 {
		t.Errorf("calls = %d; want 2", calls.Load())
	}
}

func TestRetryFilterWaitsTheBackoffForAResponseATimeoutRefused(t *testing.T) {
	t.Parallel()

	h, p := composeRetryTimeout(t, 2, time.Second)

	var calls atomic.Int32

	first := &closeTrackedBody{Reader: strings.NewReader("busy")}
	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		if calls.Add(1) > 1 {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
		}

		h.clock.Advance(2 * time.Second)

		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     retryAfterHeader("86400"),
			Body:       first,
			Request:    req,
		}, nil
	})

	// The step covers the server's wait, so a call that sleeps it still returns.
	resp, err := h.roundTrip(retryChain(t, p, engine), newRetryRequest(t, t.Context(), http.MethodGet, nil), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuietly(resp.Body)

	if resp.StatusCode != http.StatusOK || calls.Load() != 2 || !first.closed.Load() {
		t.Errorf("status %d, calls %d, first body closed %t; want 200, 2, true", resp.StatusCode, calls.Load(), first.closed.Load())
	}

	if got := h.recordedDelays(); len(got) != 1 || got[0] != 0 {
		t.Errorf("delays = %v; want the policy's backoff of 0", got)
	}
}

func TestRetryFilterKeepsTheBodyReadableAfterATimeoutComposedIntoThePolicyReturns(t *testing.T) {
	t.Parallel()

	_, p := composeRetryTimeout(t, 2, time.Second)

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		body := &contextBody{Reader: strings.NewReader("ok"), ctx: req.Context()}

		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body, Request: req}, nil
	})

	resp, err := retryChain(t, p, engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != "ok" {
		t.Errorf("body = %q, %v; want %q", got, err, "ok")
	}
}

func TestRetryFilterRetriesSafeMethods(t *testing.T) {
	t.Parallel()

	for _, method := range []string{
		http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete,
	} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()

			_, p := newRetryHarness(t, 3, 0)
			engine := httpclienttest.New(t,
				httpclienttest.Respond(http.StatusServiceUnavailable, ""),
				httpclienttest.Fail(errors.New("reset")),
				httpclienttest.Respond(http.StatusOK, "ok"))

			resp, err := retryChain(t, p, engine).RoundTrip(newRetryRequest(t, t.Context(), method, nil))
			if err != nil {
				t.Fatal(err)
			}

			_ = resp.Body.Close()

			if resp.StatusCode != http.StatusOK || engine.Calls() != 3 {
				t.Errorf("status %d after %d calls; want 200 after 3", resp.StatusCode, engine.Calls())
			}
		})
	}
}

func TestRetryFilterSendsAPostOnce(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusServiceUnavailable, ""))

	resp, err := retryChain(t, p, engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodPost, strings.NewReader("x")))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusServiceUnavailable || engine.Calls() != 1 {
		t.Errorf("status %d after %d calls; want 503 after 1", resp.StatusCode, engine.Calls())
	}
}

func TestRetryFilterRetriesAPostMarkedIdempotent(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*http.Request) *http.Request{
		"Idempotency-Key header": func(req *http.Request) *http.Request {
			req.Header.Set("Idempotency-Key", "k1")

			return req
		},
		"Idempotent attribute": func(req *http.Request) *http.Request {
			ctx := WithAttributes(req.Context())
			Idempotent().Set(AttributesFrom(ctx), true)

			return req.WithContext(ctx)
		},
	}

	for name, mark := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, p := newRetryHarness(t, 3, 0)
			engine := httpclienttest.New(t,
				httpclienttest.Respond(http.StatusBadGateway, ""),
				httpclienttest.Respond(http.StatusCreated, ""))

			req := mark(newRetryRequest(t, t.Context(), http.MethodPost, strings.NewReader("x")))

			resp, err := retryChain(t, p, engine).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			_ = resp.Body.Close()

			if resp.StatusCode != http.StatusCreated || engine.Calls() != 2 {
				t.Errorf("status %d after %d calls; want 201 after 2", resp.StatusCode, engine.Calls())
			}
		})
	}
}

func TestRetryFilterSendsABodyWithoutGetBodyOnce(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	boom := errors.New("reset")
	engine := httpclienttest.New(t, httpclienttest.Fail(boom))

	req := newRetryRequest(t, t.Context(), http.MethodPut, nil)
	req.Body = io.NopCloser(strings.NewReader("once"))

	resp, err := retryChain(t, p, engine).RoundTrip(req)
	if !errors.Is(err, boom) || resp != nil || engine.Calls() != 1 {
		t.Errorf("RoundTrip = %v, %v after %d calls; want the error after 1", resp, err, engine.Calls())
	}
}

func TestRetryFilterSendsARequestDeclaringTrailersOnceWithTheTrailerTheBodySets(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		calls    int
		checksum string
	)

	server := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)

		mu.Lock()
		calls++
		checksum = r.Trailer.Get("X-Checksum")
		mu.Unlock()

		w.WriteHeader(http.StatusServiceUnavailable)
	}))

	trailer := http.Header{"X-Checksum": nil}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, server.URL,
		&trailerBody{data: strings.NewReader("payload"), trailer: trailer})
	if err != nil {
		t.Fatal(err)
	}

	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(&trailerBody{data: strings.NewReader("payload"), trailer: trailer}), nil
	}
	req.ContentLength = -1
	req.Trailer = trailer

	_, p := newRetryHarness(t, 3, 0)

	resp, err := retryChain(t, p, NewEngine(RedirectPolicy{})).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()

	if resp.StatusCode != http.StatusServiceUnavailable || calls != 1 {
		t.Errorf("status %d after %d calls; want 503 after 1", resp.StatusCode, calls)
	}

	if checksum != "sum" {
		t.Errorf("trailer X-Checksum received = %q, want %q", checksum, "sum")
	}
}

// newRetryTrailerRequest returns a PUT whose body GetBody opens again and whose Trailer is non-nil.
func newRetryTrailerRequest(t *testing.T, ctx context.Context) *http.Request {
	t.Helper()

	req := newRetryRequest(t, ctx, http.MethodPut, strings.NewReader("payload"))
	req.Trailer = http.Header{"X-Checksum": nil}

	return req
}

func TestRetryFilterDecidesTrailersByTheRequestsOwnField(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		calls    int
		trailers []http.Header
	)

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		calls++
		trailers = append(trailers, req.Trailer)
		mu.Unlock()

		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Request: req}, nil
	})

	// An outer request's Engine records that it declares no trailers in the context this one inherits.
	ctx := context.WithValue(t.Context(), trailersDeclaredKey{}, false)
	req := newRetryTrailerRequest(t, ctx)

	_, p := newRetryHarness(t, 3, 0)

	resp, err := retryChain(t, p, engine).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()

	if resp.StatusCode != http.StatusServiceUnavailable || calls != 1 {
		t.Fatalf("status %d after %d calls; want 503 after 1", resp.StatusCode, calls)
	}

	trailers[0].Set("X-Checksum", "sum")

	if got := req.Trailer.Get("X-Checksum"); got != "sum" {
		t.Errorf("request trailer X-Checksum = %q after the attempt set it; want the attempt to share the map", got)
	}
}

func TestRetryFilterSendsARequestDeclaringTrailersOnceThroughComposedRetries(t *testing.T) {
	t.Parallel()

	_, outer := newRetryHarness(t, 3, 0)
	_, inner := newRetryHarness(t, 3, 0)

	composed, err := resilience.Compose(outer, inner)
	if err != nil {
		t.Fatal(err)
	}

	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusServiceUnavailable, ""))
	req := newRetryTrailerRequest(t, WithAttributes(t.Context()))

	resp, err := retryChain(t, composed, engine).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	attempts, ok := Attempts(AttributesFrom(req.Context()))

	if resp.StatusCode != http.StatusServiceUnavailable || engine.Calls() != 1 || !ok || attempts != 1 {
		t.Errorf("status %d after %d calls, Attempts = %d, %t; want 503 after 1, 1, true",
			resp.StatusCode, engine.Calls(), attempts, ok)
	}
}

// composeRetries returns a policy whose outer retry of outer attempts runs an inner one of inner
// attempts, which decides by its own predicate.
func composeRetries(t *testing.T, outer, inner int) resilience.Policy {
	t.Helper()

	_, first := newRetryHarness(t, outer, 0)
	_, second := newRetryHarness(t, inner, 0)

	composed, err := resilience.Compose(first, second)
	if err != nil {
		t.Fatal(err)
	}

	return composed
}

func TestRetryFilterHoldsItsRulesOnAPostThroughComposedRetries(t *testing.T) {
	t.Parallel()

	for name, opts := range map[string][]RetryOption{
		"not idempotent":            nil,
		"a classifier's DoNotRetry": {decide(DoNotRetry())},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			engine := &closeTrackedEngine{statuses: slices.Repeat([]int{http.StatusServiceUnavailable}, 9)}
			req := newRetryRequest(t, WithAttributes(t.Context()), http.MethodPost, strings.NewReader("x"))

			resp, err := retryChain(t, composeRetries(t, 3, 3), engine, opts...).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			if closed := engine.closed(); len(closed) != 1 || closed[0] {
				t.Errorf("closed = %v; want the one response open", closed)
			}

			body, err := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusServiceUnavailable || string(body) != "body" || err != nil {
				t.Errorf("status %d, body %q, %v; want 503, %q", resp.StatusCode, body, err, "body")
			}

			if attempts, ok := Attempts(AttributesFrom(req.Context())); !ok || attempts != 1 {
				t.Errorf("Attempts = %d, %t; want 1, true", attempts, ok)
			}
		})
	}
}

func TestRetryFilterSendsARefusedRedirectOnceThroughComposedRetries(t *testing.T) {
	t.Parallel()

	refused := &RedirectHostError{}
	engine := httpclienttest.New(t, httpclienttest.Fail(refused))

	resp, err := retryChain(t, composeRetries(t, 3, 3), engine).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if !errors.Is(err, refused) || resp != nil || engine.Calls() != 1 {
		t.Errorf("RoundTrip = %v, %v after %d calls; want %v after 1", resp, err, engine.Calls(), refused)
	}
}

func TestRetryFilterRetriesThroughEachOfComposedRetries(t *testing.T) {
	t.Parallel()

	engine := &closeTrackedEngine{statuses: slices.Repeat([]int{http.StatusServiceUnavailable}, 6)}

	resp, err := retryChain(t, composeRetries(t, 2, 3), engine).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("RoundTrip = %v, %v; want the last 503", resp, err)
	}

	if closed := engine.closed(); !slices.Equal(closed, []bool{true, true, true, true, true, false}) {
		t.Errorf("closed = %v; want 2 times 3 responses, the last one open", closed)
	}
}

// policyFunc is a policy whose Do is the function.
type policyFunc func(ctx context.Context, op func(context.Context) error) error

func (policyFunc) Name() string { return "func" }

func (f policyFunc) Do(ctx context.Context, op func(context.Context) error) error { return f(ctx, op) }

func TestRetryClassifierDoNotRetryHoldsWhenATimeoutReplacesTheAttemptsError(t *testing.T) {
	t.Parallel()

	h, retryTimeout := composeRetryTimeout(t, 2, time.Second)

	// The deadline passes between the end of the attempt and the timeout's own check.
	late := policyFunc(func(ctx context.Context, op func(context.Context) error) error {
		err := op(ctx)
		h.clock.Advance(2 * time.Second)

		return err
	})

	composed, err := resilience.Compose(retryTimeout, late)
	if err != nil {
		t.Fatal(err)
	}

	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable}}

	resp, err := retryChain(t, composed, engine, decide(DoNotRetry())).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want a timeout refusal", resp, err)
	}

	if closed := engine.closed(); !slices.Equal(closed, []bool{true}) {
		t.Errorf("closed = %v; want the one response closed", closed)
	}
}

func TestRetryClassifierIsAskedAboutASendATimeoutEnded(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		beneath, composed bool
	}{
		"a timeout composed into the policy":  {},
		"a timeout composed into two retries": {composed: true},
		"a TimeoutFilter beneath the Filter":  {beneath: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, p := composeRetryTimeout(t, 2, time.Second)

			var sent, asked atomic.Int32

			engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
				sent.Add(1)
				<-req.Context().Done()

				return nil, req.Context().Err()
			})

			if tc.composed {
				_, outer := newRetryHarness(t, 2, 0)

				var err error
				if p, err = resilience.Compose(outer, p); err != nil {
					t.Fatal(err)
				}
			}

			var beneath []Filter

			if tc.beneath {
				h, p = newRetryHarness(t, 2, 0)

				timeout, err := resilience.NewTimeout("api", time.Second, resilience.WithClock(h.clock))
				if err != nil {
					t.Fatal(err)
				}

				f, err := TimeoutFilter(timeout)
				if err != nil {
					t.Fatal(err)
				}

				beneath = []Filter{f}
			}

			retry, err := RetryFilter(p, WithRetryClassifier(func(o RetryOutcome) (RetryDecision, bool) {
				asked.Add(1)

				return DoNotRetry(), errors.Is(o.Err, context.DeadlineExceeded)
			}))
			if err != nil {
				t.Fatal(err)
			}

			tr, err := NewChain(engine, append(beneath, retry)...)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := h.roundTrip(tr, newRetryRequest(t, t.Context(), http.MethodGet, nil), 2*time.Second)

			var refusal *resilience.RefusalError
			if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout || resp != nil {
				t.Fatalf("RoundTrip = %v, %v; want a timeout refusal", resp, err)
			}

			if sent.Load() != 1 || asked.Load() != 1 {
				t.Errorf("sent %d times, classifier asked %d times; want 1, 1", sent.Load(), asked.Load())
			}
		})
	}
}

// composeRetriesTimeout returns a policy whose outer retry runs an inner one, which bounds
// each of its attempts by a timeout of a second and then by the members.
// Each member is built from the harness whose clock the timeout runs on.
func composeRetriesTimeout(t *testing.T, members ...func(*retryHarness) resilience.Policy) resilience.Policy {
	t.Helper()

	_, outer := newRetryHarness(t, 2, 0)
	h, inner := composeRetryTimeout(t, 2, time.Second)

	policies := []resilience.Policy{outer, inner}
	for _, member := range members {
		policies = append(policies, member(h))
	}

	composed, err := resilience.Compose(policies...)
	if err != nil {
		t.Fatal(err)
	}

	return composed
}

func TestRetryFilterHoldsItsRulesOnASuccessATimeoutReplaced(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		method  string
		body    io.Reader
		getBody bool
		closed  []bool
	}{
		"POST":                {method: http.MethodPost, body: strings.NewReader("x"), getBody: true, closed: []bool{false}},
		"PUT without GetBody": {method: http.MethodPut, body: strings.NewReader("x"), closed: []bool{false}},
		"GET":                 {method: http.MethodGet, getBody: true, closed: []bool{true, false}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The first deadline passes between the end of the attempt and the timeout's own check.
			p := composeRetriesTimeout(t, func(h *retryHarness) resilience.Policy {
				var once sync.Once

				return policyFunc(func(ctx context.Context, op func(context.Context) error) error {
					err := op(ctx)

					once.Do(func() { h.clock.Advance(2 * time.Second) })

					return err
				})
			})

			engine := &closeTrackedEngine{statuses: slices.Repeat([]int{http.StatusCreated}, 4)}
			req := newRetryRequest(t, t.Context(), tc.method, tc.body)

			if !tc.getBody {
				req.GetBody = nil
			}

			resp, err := retryChain(t, p, engine).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			if closed := engine.closed(); !slices.Equal(closed, tc.closed) {
				t.Errorf("closed = %v; want %v", closed, tc.closed)
			}

			body, err := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusCreated || string(body) != "body" || err != nil {
				t.Errorf("status %d, body %q, %v; want 201, %q", resp.StatusCode, body, err, "body")
			}
		})
	}
}

func TestRetryFilterSendsAPostOnceWhenTheDeadlinePassesBeforeItsResponse(t *testing.T) {
	t.Parallel()

	var clk *clocktest.Manual

	p := composeRetriesTimeout(t, func(h *retryHarness) resilience.Policy {
		clk = h.clock

		return policyFunc(func(ctx context.Context, op func(context.Context) error) error { return op(ctx) })
	})

	tracked := &closeTrackedEngine{statuses: slices.Repeat([]int{http.StatusCreated}, 4)}
	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		clk.Advance(2 * time.Second)

		return tracked.RoundTrip(req)
	})

	resp, err := retryChain(t, p, engine).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodPost, strings.NewReader("x")))

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want a timeout refusal", resp, err)
	}

	if closed := tracked.closed(); !slices.Equal(closed, []bool{true}) {
		t.Errorf("closed = %v; want the one response closed", closed)
	}
}

func TestRetryFilterSendsAPostOnceThroughConcurrentAttempts(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32

	sending, release := make(chan struct{}), make(chan struct{})
	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(sending)
			<-release
		}

		return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	})

	p := policyFunc(func(ctx context.Context, op func(context.Context) error) error {
		first := make(chan error, 1)

		go func() { first <- op(ctx) }()

		<-sending

		if err := op(ctx); err == nil {
			t.Error("an attempt refused while another is in flight = nil; want an error")
		}

		close(release)

		return <-first
	})

	resp, err := retryChain(t, p, engine).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodPost, strings.NewReader("x")))
	if err != nil || resp == nil || resp.StatusCode != http.StatusCreated || calls.Load() != 1 {
		t.Errorf("RoundTrip = %v, %v after %d calls; want the 201 after 1", resp, err, calls.Load())
	}
}

func TestRetryCallADecisionToRetryAPostSendsItOnceMore(t *testing.T) {
	t.Parallel()

	for name, asked := range map[string]bool{"approved by the policy": true, "asked by the attempt": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var cfg retryConfig
			decideStatus(http.StatusServiceUnavailable, RetryAfter(0))(&cfg)

			engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable, http.StatusCreated, http.StatusCreated}}
			call := &retryCall{cfg: cfg, next: engine, req: newRetryRequest(t, t.Context(), http.MethodPost, nil)}

			err := call.attempt(t.Context())
			if asked && !call.retry(resilience.Attempt{Err: err}) {
				t.Fatal("retry = false for a decision to retry; want true")
			}

			for range 2 {
				if err := call.attempt(t.Context()); err != nil {
					t.Errorf("attempt = %v; want nil", err)
				}
			}

			if closed := engine.closed(); !slices.Equal(closed, []bool{true, false}) {
				t.Errorf("closed = %v; want the 503 closed and one 201 open", closed)
			}
		})
	}
}

func TestRetryCallAttemptAfterARefusalOfAnotherPolicySendsNothing(t *testing.T) {
	t.Parallel()

	refused := &resilience.RefusalError{Reason: resilience.ReasonCircuitOpen}
	engine := httpclienttest.New(t, httpclienttest.Fail(refused))
	call := &retryCall{next: engine, req: newRetryRequest(t, t.Context(), http.MethodGet, nil), retryable: true}

	for range 2 {
		if err := call.attempt(t.Context()); !errors.Is(err, refused) {
			t.Errorf("attempt = %v; want the refusal", err)
		}
	}

	if engine.Calls() != 1 {
		t.Errorf("sent %d times; want 1", engine.Calls())
	}
}

func TestRetryCallADecisionToRetryAPostIsSpentWhileItsAttemptIsSent(t *testing.T) {
	t.Parallel()

	var (
		cfg  retryConfig
		call *retryCall
	)

	decideStatus(http.StatusServiceUnavailable, RetryAfter(0))(&cfg)

	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable, http.StatusCreated, http.StatusCreated}}
	next := TransportFunc(func(req *http.Request) (*http.Response, error) {
		if Attempt(req.Context()) == 2 {
			if err := call.attempt(t.Context()); err == nil {
				t.Error("an attempt refused while another is in flight = nil; want an error")
			}
		}

		return engine.RoundTrip(req)
	})
	call = &retryCall{cfg: cfg, next: next, req: newRetryRequest(t, t.Context(), http.MethodPost, nil)}

	_ = call.attempt(t.Context())

	if err := call.attempt(t.Context()); err != nil {
		t.Errorf("attempt = %v; want nil", err)
	}

	if closed := engine.closed(); !slices.Equal(closed, []bool{true, false}) {
		t.Errorf("closed = %v; want the 503 closed and one 201 open", closed)
	}
}

func TestRetryCallAttemptAfterTheRequestContextEndedSendsNothing(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	engine := httpclienttest.New(t, httpclienttest.Fail(errors.New("reset")))
	call := &retryCall{next: engine, req: newRetryRequest(t, ctx, http.MethodGet, nil), retryable: true}

	_ = call.attempt(t.Context())

	cancel()

	if err := call.attempt(t.Context()); err != context.Canceled || engine.Calls() != 1 {
		t.Errorf("attempt = %v after %d sends; want context.Canceled after 1", err, engine.Calls())
	}

	if !call.mu.TryLock() {
		t.Fatal("the call's mutex is held after attempt returned; want it released")
	}

	call.mu.Unlock()

	if call.retry(resilience.Attempt{Err: errors.New("reset")}) {
		t.Error("retry = true for a request whose context has ended; want false")
	}
}

// A policy that fails without an attempt is retried by the rules on the request, after its backoff.
func TestRetryFilterWaitsTheBackoffForAPolicyThatFailsWithoutAnAttempt(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		method string
		fails  int
		delays []time.Duration
		sent   int
	}{
		"before the first attempt":           {http.MethodGet, 1, []time.Duration{time.Minute}, 1},
		"before the first attempt of a POST": {http.MethodPost, 1, nil, 0},
		"after a Retry-After":                {http.MethodGet, 2, []time.Duration{7 * time.Second, time.Minute}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, retry := newRetryHarness(t, 3, time.Minute)
			calls := 0
			flaky := policyFunc(func(ctx context.Context, op func(context.Context) error) error {
				if calls++; calls == tc.fails {
					return errors.New("flaky")
				}

				return op(ctx)
			})

			p, err := resilience.Compose(retry, flaky)
			if err != nil {
				t.Fatal(err)
			}

			engine := &closeTrackedEngine{
				statuses: []int{http.StatusServiceUnavailable, http.StatusOK},
				headers:  []http.Header{retryAfterHeader("7")},
			}
			if tc.fails == 1 {
				engine.statuses[0] = http.StatusOK
			}

			resp, err := h.roundTrip(retryChain(t, p, engine), newRetryRequest(t, t.Context(), tc.method, nil), time.Minute)
			if (err == nil) != (tc.sent > 0) {
				t.Fatalf("RoundTrip = %v, %v; want a response %t", resp, err, tc.sent > 0)
			}

			if got := h.recordedDelays(); !slices.Equal(got, tc.delays) || len(engine.closed()) != tc.sent {
				t.Errorf("delays = %v, sent %d; want %v, %d", got, len(engine.closed()), tc.delays, tc.sent)
			}
		})
	}
}

func TestRetryFilterDoesNotRetryAConfigurationErrorOfAComposedPolicy(t *testing.T) {
	t.Parallel()

	_, retry := newRetryHarness(t, 3, 0)
	bad := resilience.NewConfigError("api", "permits", "bad")
	calls := 0

	p, err := resilience.Compose(retry, policyFunc(func(context.Context, func(context.Context) error) error {
		calls++

		return bad
	}))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := retryChain(t, p, httpclienttest.New(t)).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != bad || resp != nil || calls != 1 {
		t.Errorf("RoundTrip = %v, %v after %d calls of the policy; want %v after 1", resp, err, calls, bad)
	}
}

func TestRetryFilterSendsARequestDeclaringTrailersOnceDuringAnAttemptAndAfterASuccess(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32

	sending, release := make(chan struct{}), make(chan struct{})
	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			sending <- struct{}{}
			<-release
		}

		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	})

	p := policyFunc(func(ctx context.Context, op func(context.Context) error) error {
		first := make(chan error, 1)

		go func() { first <- op(ctx) }()

		<-sending

		if err := op(ctx); err == nil {
			t.Error("an attempt refused while another is in flight = nil; want an error")
		}

		close(release)

		return errors.Join(<-first, op(ctx))
	})

	resp, err := retryChain(t, p, engine).RoundTrip(newRetryTrailerRequest(t, t.Context()))
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK || calls.Load() != 1 {
		t.Errorf("RoundTrip = %v, %v after %d calls; want the 200 after 1", resp, err, calls.Load())
	}
}

func TestRetryFilterSendsARequestDeclaringTrailersWithoutGetBody(t *testing.T) {
	t.Parallel()

	var (
		mu        sync.Mutex
		getBodies []bool
	)

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		getBodies = append(getBodies, req.GetBody != nil)
		mu.Unlock()

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
	})

	_, p := newRetryHarness(t, 3, 0)

	resp, err := retryChain(t, p, engine).RoundTrip(newRetryTrailerRequest(t, t.Context()))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()

	if len(getBodies) != 1 || getBodies[0] {
		t.Errorf("GetBody set on the attempts = %v; want one attempt without it", getBodies)
	}
}

func TestRetryFilterRetriesAPostWithAnIdempotencyKeyInAnyCase(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusCreated, ""))

	req := newRetryRequest(t, t.Context(), http.MethodPost, strings.NewReader("x"))
	req.Header["idempotency-key"] = []string{"k1"}

	resp, err := retryChain(t, p, engine).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusCreated || engine.Calls() != 2 {
		t.Errorf("status %d after %d calls; want 201 after 2", resp.StatusCode, engine.Calls())
	}
}

func TestRetryFilterDoesNotRetryAPostWhoseIdempotencyKeyHasNoValue(t *testing.T) {
	t.Parallel()

	for name, values := range map[string][]string{"no values": nil, "empty value": {""}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, p := newRetryHarness(t, 3, 0)
			engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusServiceUnavailable, ""))

			req := newRetryRequest(t, t.Context(), http.MethodPost, strings.NewReader("x"))
			req.Header["Idempotency-Key"] = values

			resp, err := retryChain(t, p, engine).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			_ = resp.Body.Close()

			if engine.Calls() != 1 {
				t.Errorf("%d calls; want 1", engine.Calls())
			}
		})
	}
}

func TestRetryFilterDoesNotRetryARetryAfterBeyondAUint64(t *testing.T) {
	t.Parallel()

	h, p := newRetryHarness(t, 2, 0)
	engine := &closeTrackedEngine{
		statuses: []int{http.StatusTooManyRequests, http.StatusOK},
		headers:  []http.Header{retryAfterHeader("18446744073709551616")},
	}
	tr := retryChain(t, p, engine, WithRetryClock(h.clock))

	resp, err := h.roundTrip(tr, newRetryRequest(t, t.Context(), http.MethodGet, nil), time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	closed := engine.closed()

	if resp.StatusCode != http.StatusTooManyRequests || len(closed) != 1 || closed[0] {
		t.Errorf("status %d, closed %v; want the 429 returned unclosed", resp.StatusCode, closed)
	}
}

func TestRetryFilterDoesNotRetryRefusalsAndConfigurationErrors(t *testing.T) {
	t.Parallel()

	cases := map[string]error{
		"bulkhead refusal":     resilience.NewRefusal("bulkhead", resilience.ReasonBulkheadFull),
		"circuit refusal":      resilience.NewRefusal("circuit", resilience.ReasonCircuitOpen),
		"policy configuration": resilience.NewConfigError("api", "MaxAttempts", "bad"),
		"client configuration": &ConfigError{Field: "Host", Reason: "bad"},
	}

	for name, cause := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, p := newRetryHarness(t, 3, 0)
			engine := httpclienttest.New(t, httpclienttest.Fail(cause))

			resp, err := retryChain(t, p, engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
			if !errors.Is(err, cause) || resp != nil || engine.Calls() != 1 {
				t.Errorf("RoundTrip = %v, %v after %d calls; want %v after 1", resp, err, engine.Calls(), cause)
			}
		})
	}
}

func TestRetryFilterRetriesATimeoutRefusal(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := httpclienttest.New(t,
		httpclienttest.Fail(resilience.NewRefusal("deadline", resilience.ReasonTimeout)),
		httpclienttest.Respond(http.StatusOK, ""))

	resp, err := retryChain(t, p, engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if engine.Calls() != 2 {
		t.Errorf("calls = %d; want 2", engine.Calls())
	}
}

func TestRetryFilterStopsWhenTheContextEndsDuringTheWait(t *testing.T) {
	t.Parallel()

	h, p := newRetryHarness(t, 3, time.Hour)
	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable}}
	tr := retryChain(t, p, engine)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		resp, err := tr.RoundTrip(newRetryRequest(t, ctx, http.MethodGet, nil))
		if resp != nil {
			err = errors.New("a response was returned")
		}
		done <- err
	}()

	for h.clock.Pending() == 0 {
		time.Sleep(time.Millisecond)
	}

	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v; want context.Canceled", err)
	}

	if closed := engine.closed(); len(closed) != 1 || !closed[0] {
		t.Errorf("closed = %v; want the held response closed", closed)
	}
}

func TestRetryFilterClosesTheHeldResponseWhenThePolicyReturnsTheContextsError(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	p := policyFunc(func(opCtx context.Context, op func(context.Context) error) error {
		_ = op(opCtx)

		cancel()

		return ctx.Err()
	})
	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable}}

	resp, err := retryChain(t, p, engine).RoundTrip(newRetryRequest(t, ctx, http.MethodGet, nil))
	if !errors.Is(err, context.Canceled) || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want context.Canceled", resp, err)
	}

	if closed := engine.closed(); len(closed) != 1 || !closed[0] {
		t.Errorf("closed = %v; want the held response closed", closed)
	}
}

func TestRetryFilterClosesARequestBodyItNeverSends(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := httpclienttest.New(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	body := &closeTrackedBody{Reader: strings.NewReader("x")}
	req := newRetryRequest(t, ctx, http.MethodPut, body)

	resp, err := retryChain(t, p, engine).RoundTrip(req)
	if !errors.Is(err, context.Canceled) || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want context.Canceled", resp, err)
	}

	if !body.closed.Load() {
		t.Error("the request body was not closed")
	}
}

func TestRetryFilterWaitsForRetryAfter(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		value string
		want  time.Duration
	}{
		"seconds":     {"7", 7 * time.Second},
		"date":        {retryStart().Add(12 * time.Second).Format(http.TimeFormat), 12 * time.Second},
		"past date":   {retryStart().Add(-time.Minute).Format(http.TimeFormat), 0},
		"unparseable": {"soon", time.Hour},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, p := newRetryHarness(t, 2, time.Hour)
			engine := httpclienttest.New(t,
				httpclienttest.Respond(http.StatusServiceUnavailable, "", httpclienttest.Header("Retry-After", tc.value)),
				httpclienttest.Respond(http.StatusOK, ""))
			tr := retryChain(t, p, engine, WithRetryClock(h.clock))

			resp, err := h.roundTrip(tr, newRetryRequest(t, t.Context(), http.MethodGet, nil), time.Hour)
			if err != nil {
				t.Fatal(err)
			}

			_ = resp.Body.Close()

			if delays := h.recordedDelays(); len(delays) != 1 || delays[0] != tc.want {
				t.Errorf("delays = %v; want [%v]", delays, tc.want)
			}
		})
	}
}

func TestRetryFilterRetryAfterCeiling(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		opts    []RetryOption
		seconds int
		retried bool
	}{
		"default at the ceiling":   {nil, 30, true},
		"default above it":         {nil, 31, false},
		"zero selects the default": {[]RetryOption{WithRetryAfterCeiling(0)}, 31, false},
		"set at the ceiling":       {[]RetryOption{WithRetryAfterCeiling(10 * time.Second)}, 10, true},
		"set above it":             {[]RetryOption{WithRetryAfterCeiling(10 * time.Second)}, 11, false},
		"negative sets none":       {[]RetryOption{WithRetryAfterCeiling(-1)}, 3600, true},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, p := newRetryHarness(t, 2, 0)
			engine := &closeTrackedEngine{
				statuses: []int{http.StatusTooManyRequests, http.StatusOK},
				headers:  []http.Header{retryAfterHeader(strconv.Itoa(tc.seconds))},
			}
			tr := retryChain(t, p, engine, append([]RetryOption{WithRetryClock(h.clock)}, tc.opts...)...)

			resp, err := h.roundTrip(tr, newRetryRequest(t, t.Context(), http.MethodGet, nil), time.Hour)
			if err != nil {
				t.Fatal(err)
			}

			closed := engine.closed()

			if tc.retried {
				if resp.StatusCode != http.StatusOK || len(closed) != 2 || !closed[0] || closed[1] {
					t.Errorf("status %d, closed %v; want 200 with the 429 closed", resp.StatusCode, closed)
				}

				return
			}

			if resp.StatusCode != http.StatusTooManyRequests || len(closed) != 1 || closed[0] {
				t.Errorf("status %d, closed %v; want the 429 returned unclosed", resp.StatusCode, closed)
			}
		})
	}
}

func TestRetryFilterReturnsTheLastResponseWhenAttemptsRunOut(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusInternalServerError}}

	resp, err := retryChain(t, p, engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d; want 500", resp.StatusCode)
	}

	if closed := engine.closed(); len(closed) != 3 || !closed[0] || !closed[1] || closed[2] {
		t.Errorf("closed = %v; want the first two closed and the last open", closed)
	}
}

func TestRetryFilterSendsEachAttemptAsItsOwnClone(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusOK}}

	req := newRetryRequest(t, t.Context(), http.MethodPut, strings.NewReader("payload"))

	resp, err := retryChain(t, p, engine).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if len(engine.requests) != 3 {
		t.Fatalf("attempts = %d; want 3", len(engine.requests))
	}

	for i, sent := range engine.requests {
		if sent == req || Attempt(sent.Context()) != i+1 || engine.payloads[i] != "payload" {
			t.Errorf("attempt %d: original %t, number %d, body %q", i+1, sent == req, Attempt(sent.Context()), engine.payloads[i])
		}

		for _, other := range engine.requests[:i] {
			if sent == other || sent.Body == other.Body {
				t.Errorf("attempt %d shares a request or a body with an earlier one", i+1)
			}
		}
	}

	if Attempt(req.Context()) != 1 {
		t.Error("the original request's context records an attempt")
	}
}

func TestRetryFilterRecordsTheAttemptsForAnOuterFilter(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusOK, ""))

	retry, err := RetryFilter(p)
	if err != nil {
		t.Fatal(err)
	}

	var (
		got int
		ok  bool
	)

	outer := NewFilter("observe", OrderObservability, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(req)
			got, ok = Attempts(AttributesFrom(req.Context()))

			return resp, err
		})
	})

	tr, err := NewChain(engine, retry, outer)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := tr.RoundTrip(newRetryRequest(t, WithAttributes(t.Context()), http.MethodGet, nil))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if !ok || got != 2 {
		t.Errorf("Attempts = %d, %t; want 2, true", got, ok)
	}
}

// retrySet returns a policy set whose retries wait no time.
func retrySet(t *testing.T) *resilience.PolicySet {
	t.Helper()

	b, err := resilience.FixedBackoff(0)
	if err != nil {
		t.Fatal(err)
	}

	set, err := resilience.NewPolicySet(
		resilience.WithSetClock(clocktest.New(retryStart())),
		resilience.WithKindDefaults(func(c *resilience.RetryConfig) { c.Backoff = b }))
	if err != nil {
		t.Fatal(err)
	}

	return set
}

func TestRetryFilterByRefusesANilSetOrNamer(t *testing.T) {
	t.Parallel()

	namer := func(*http.Request) string { return "api" }

	var cfgErr *ConfigError
	if _, err := RetryFilterBy(nil, namer); !errors.As(err, &cfgErr) {
		t.Errorf("nil set: err = %v; want a *ConfigError", err)
	}

	if _, err := RetryFilterBy(retrySet(t), nil); !errors.As(err, &cfgErr) {
		t.Errorf("nil namer: err = %v; want a *ConfigError", err)
	}
}

func TestRetryFilterByRetriesThroughTheNamedPolicy(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusOK, ""))

	f, err := RetryFilterBy(retrySet(t), func(*http.Request) string { return "api" })
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "retry" || f.Order() != OrderRetry {
		t.Errorf("filter = %q at %d; want %q at %d", f.Name(), f.Order(), "retry", OrderRetry)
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

	if resp.StatusCode != http.StatusOK || engine.Calls() != 2 {
		t.Errorf("status %d after %d calls; want 200 after 2", resp.StatusCode, engine.Calls())
	}
}

func TestRetryFilterByFailsARequestWithAnEmptyName(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t)

	f, err := RetryFilterBy(retrySet(t), func(*http.Request) string { return "" })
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

func TestRetryFilterFailsATransportReturningNeitherResponseNorError(t *testing.T) {
	t.Parallel()

	h, p := newRetryHarness(t, 2, time.Millisecond)
	engine := TransportFunc(func(*http.Request) (*http.Response, error) { return nil, nil })

	resp, err := h.roundTrip(retryChain(t, p, engine), newRetryRequest(t, t.Context(), http.MethodGet, nil), time.Millisecond)
	if resp != nil || err == nil {
		t.Errorf("got response %v and error %v; want a nil response and an error", resp, err)
	}
}

func TestAttemptStatusErrorNamesTheStatus(t *testing.T) {
	t.Parallel()

	if got, want := (attemptStatusError{code: 503}).Error(), "httpclient: attempt received status 503"; got != want {
		t.Errorf("Error = %q; want %q", got, want)
	}
}

func TestRetryFilterReturnsTheErrorOfAGetBodyThatFailsOnARetry(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	boom := errors.New("reopen")
	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}

	req := newRetryRequest(t, t.Context(), http.MethodPut, strings.NewReader("payload"))
	req.GetBody = func() (io.ReadCloser, error) { return nil, boom }

	resp, err := retryChain(t, p, engine).RoundTrip(req)
	if !errors.Is(err, boom) || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want the GetBody error and no response", resp, err)
	}

	if closed := engine.closed(); len(closed) != 1 || !closed[0] {
		t.Errorf("closed %v; want the one 503 closed", closed)
	}
}

func TestRetryFilterReturnsAResponseWithoutABody(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 2, 0)
	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Request: req}, nil
	})

	resp, err := retryChain(t, p, engine).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil || resp == nil || resp.Body != nil || resp.StatusCode != http.StatusNoContent {
		t.Errorf("RoundTrip = %v, %v; want the 204 with no body", resp, err)
	}
}

func TestRetryCallAttemptAfterTheCallEndedSendsNothing(t *testing.T) {
	t.Parallel()

	sent := 0
	call := &retryCall{
		next: TransportFunc(func(*http.Request) (*http.Response, error) {
			sent++

			return nil, errors.New("sent")
		}),
		req:  newRetryRequest(t, t.Context(), http.MethodGet, nil),
		done: true,
	}

	if err := call.attempt(t.Context()); !errors.Is(err, context.Canceled) || sent != 0 || call.attempts != 0 {
		t.Errorf("attempt = %v after %d sends, %d attempts; want Canceled, 0, 0", err, sent, call.attempts)
	}
}

func TestRetryCallDiscardsAResponseThatArrivesAfterTheCallEnded(t *testing.T) {
	t.Parallel()

	body := &closeTrackedBody{Reader: strings.NewReader("late")}
	call := &retryCall{req: newRetryRequest(t, t.Context(), http.MethodGet, nil)}
	call.next = TransportFunc(func(req *http.Request) (*http.Response, error) {
		call.mu.Lock()
		call.done = true
		call.mu.Unlock()

		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body, Request: req}, nil
	})

	if err := call.attempt(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("attempt = %v; want Canceled", err)
	}

	if !body.closed.Load() || call.held != nil {
		t.Errorf("body closed %t, held %v; want the response closed and not held", body.closed.Load(), call.held)
	}
}

func TestRetryAfterSecondsBeyondADurationAreTheLongestWait(t *testing.T) {
	t.Parallel()

	d, ok := retryAfter(retryAfterHeader("99999999999999"), retryStart())
	if !ok || d != math.MaxInt64 {
		t.Errorf("retryAfter = %v, %t; want the longest duration, true", d, ok)
	}
}

func TestRetryCallAttemptAfterTheCallEndedReleasesTheLock(t *testing.T) {
	t.Parallel()

	call := &retryCall{req: newRetryRequest(t, t.Context(), http.MethodGet, nil), done: true}

	if err := call.attempt(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("attempt = %v; want Canceled", err)
	}

	if !call.mu.TryLock() {
		t.Fatal("the call's mutex is still held after attempt returned")
	}

	call.mu.Unlock()
}

func TestRetryCallRunReleasesTheLock(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 2, 0)
	call := &retryCall{
		cfg:       retryConfig{clock: clocktest.New(retryStart()), ceiling: defaultRetryAfterCeiling},
		next:      &closeTrackedEngine{statuses: []int{http.StatusOK}},
		req:       newRetryRequest(t, t.Context(), http.MethodGet, nil),
		retryable: true,
	}

	resp, err := call.run(p)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if !call.mu.TryLock() {
		t.Fatal("the call's mutex is still held after run returned")
	}

	call.mu.Unlock()
}

// liveCallbacks returns the callbacks registered on ctx and not stopped.
func liveCallbacks(ctx *afterFuncContext) int32 {
	return ctx.registered.Load() - ctx.stopped.Load()
}

func TestRetryCallAttemptReleasesTheRequestAndOperationContexts(t *testing.T) {
	t.Parallel()

	body := func() io.ReadCloser { return &closeTrackedBody{Reader: strings.NewReader("ok")} }

	cases := map[string]struct {
		next    TransportFunc
		getBody bool
	}{
		"transport error": {next: func(*http.Request) (*http.Response, error) { return nil, errors.New("reset") }},
		"nil response":    {next: func(*http.Request) (*http.Response, error) { return nil, nil }},
		"response without a body": {next: func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Request: req}, nil
		}},
		"GetBody error": {getBody: true, next: func(*http.Request) (*http.Response, error) {
			return nil, errors.New("sent")
		}},
		"response with a body": {next: func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body(), Request: req}, nil
		}},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			reqCtx, opCtx := newAfterFuncContext(), newAfterFuncContext()
			call := &retryCall{next: tc.next, req: newRetryRequest(t, reqCtx, http.MethodPut, nil)}

			if tc.getBody {
				call.attempts, call.verdict = 1, retryVerdict{again: true}
				call.req.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("reopen") }
			}

			_ = call.attempt(opCtx)

			if opCtx.registered.Load() != 1 || liveCallbacks(opCtx) != 0 {
				t.Errorf("operation context: %d registered, %d live; want 1, 0", opCtx.registered.Load(), liveCallbacks(opCtx))
			}

			if call.held == nil || call.held.Body == nil {
				if reqCtx.registered.Load() != 1 || liveCallbacks(reqCtx) != 0 {
					t.Errorf("request context: %d registered, %d live; want 1, 0", reqCtx.registered.Load(), liveCallbacks(reqCtx))
				}

				return
			}

			if liveCallbacks(reqCtx) != 1 {
				t.Errorf("request context: %d live before the body is closed; want 1", liveCallbacks(reqCtx))
			}

			_ = call.held.Body.Close()

			if liveCallbacks(reqCtx) != 0 {
				t.Errorf("request context: %d live after the body is closed; want 0", liveCallbacks(reqCtx))
			}
		})
	}
}

func TestRetryCallAttemptEndedWithTheOperationContextFailsWithItsCause(t *testing.T) {
	t.Parallel()

	stopped := errors.New("operation ended")
	boom := errors.New("reset")

	opCtx, cancelOp := context.WithCancelCause(t.Context())
	call := &retryCall{
		next: TransportFunc(func(req *http.Request) (*http.Response, error) {
			cancelOp(stopped)
			<-req.Context().Done()

			return nil, boom
		}),
		req: newRetryRequest(t, t.Context(), http.MethodGet, nil),
	}

	if err := call.attempt(opCtx); err != stopped {
		t.Errorf("attempt = %v; want the operation context's cause itself", err)
	}
}

func TestRetryCallAttemptEndedBeforeTheRequestContextFailsWithThePlainCause(t *testing.T) {
	t.Parallel()

	stopped := errors.New("operation ended")
	opCtx, cancelOp := context.WithCancelCause(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	call := &retryCall{
		next: TransportFunc(func(req *http.Request) (*http.Response, error) {
			cancelOp(stopped)
			<-req.Context().Done()
			cancel()

			return nil, fmt.Errorf("send: %w", context.Cause(req.Context()))
		}),
		req: newRetryRequest(t, ctx, http.MethodGet, nil),
	}

	if err := call.attempt(opCtx); err != stopped {
		t.Errorf("attempt = %v; want the operation context's cause itself", err)
	}
}

// The context of a request sent within an attempt of another retry Filter ends with that Filter's
// attemptEnd, which leaves this call's operation context live.
func TestRetryCallAttemptEndedByAnEnclosingRetryFilterReleasesTheOperationContext(t *testing.T) {
	t.Parallel()

	stopped := errors.New("enclosing operation ended")
	ctx, cancel := context.WithCancelCause(t.Context())
	opCtx := newAfterFuncContext()
	call := &retryCall{
		next: TransportFunc(func(req *http.Request) (*http.Response, error) {
			cancel(&attemptEnd{cause: stopped})

			return nil, context.Cause(req.Context())
		}),
		req: newRetryRequest(t, ctx, http.MethodGet, nil),
	}

	if err := call.attempt(opCtx); err != stopped {
		t.Errorf("attempt = %v; want the enclosing operation's cause itself", err)
	}

	if opCtx.registered.Load() != 1 || liveCallbacks(opCtx) != 0 {
		t.Errorf("operation context: %d registered, %d live; want 1, 0", opCtx.registered.Load(), liveCallbacks(opCtx))
	}
}

// endedContext is a context that has ended without telling the contexts derived from it.
type endedContext struct {
	context.Context

	ended atomic.Bool
}

func (c *endedContext) Err() error {
	if c.ended.Load() {
		return context.Canceled
	}

	return c.Context.Err()
}

func TestRetryCallAttemptDoesNotMarkARequestEndThatReachesTheOperationContextFirst(t *testing.T) {
	t.Parallel()

	userLeft := errors.New("user left")
	opCtx, cancelOp := context.WithCancelCause(t.Context())
	ctx := &endedContext{Context: t.Context()}
	call := &retryCall{
		next: TransportFunc(func(req *http.Request) (*http.Response, error) {
			ctx.ended.Store(true)
			cancelOp(userLeft)
			<-req.Context().Done()

			if cause := context.Cause(req.Context()); cause != userLeft {
				t.Errorf("cause = %#v; want the request's cause itself", cause)
			}

			return nil, userLeft
		}),
		req: newRetryRequest(t, ctx, http.MethodGet, nil),
	}

	if err := call.attempt(opCtx); !errors.Is(err, userLeft) {
		t.Errorf("attempt = %v; want the send's error", err)
	}
}

func TestRetryCallAttemptEndedWithTheRequestContextFailsWithTheTransportError(t *testing.T) {
	t.Parallel()

	boom := errors.New("reset")

	ctx, cancel := context.WithCancelCause(t.Context())
	call := &retryCall{
		next: TransportFunc(func(req *http.Request) (*http.Response, error) {
			cancel(errors.New("request ended"))
			<-req.Context().Done()

			return nil, boom
		}),
		req: newRetryRequest(t, ctx, http.MethodGet, nil),
	}

	if err := call.attempt(t.Context()); !errors.Is(err, boom) {
		t.Errorf("attempt = %v; want the transport's error", err)
	}
}

func TestRetryCallWithAZeroCeilingDoesNotRetryAnyWait(t *testing.T) {
	t.Parallel()

	call := &retryCall{
		cfg:       retryConfig{clock: clocktest.New(retryStart())},
		next:      &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable}, headers: []http.Header{retryAfterHeader("1")}},
		req:       newRetryRequest(t, t.Context(), http.MethodGet, nil),
		retryable: true,
	}

	if call.retry(resilience.Attempt{Number: 1, Err: call.attempt(t.Context())}) {
		t.Error("retry = true for a Retry-After of 1s under a ceiling of 0; want false")
	}

	if call.follows(RetryAfter(time.Second)) {
		t.Error("follows = true for a decided wait of 1s under a ceiling of 0; want false")
	}
}

// The bubble's clock stands still while the test runs, so the wait is exactly the time left.
func TestRetryCallFollowsAWaitOfExactlyTheTimeLeft(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		call := &retryCall{cfg: retryConfig{ceiling: -1}, req: newRetryRequest(t, ctx, http.MethodGet, nil)}

		if !call.follows(RetryAfter(time.Second)) {
			t.Error("follows = false for a wait of exactly the time left; want true")
		}
	})
}

// The verdict on an attempt is settled by what the attempt itself ended with, whatever error the policy
// hands the predicate and the delay hook in its place.
func TestRetryCallHoldsTheVerdictOfTheAttemptWhateverThePolicyReports(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		status int
		after  string
		again  bool
		wait   time.Duration
		waits  bool
	}{
		"a failed status":                         {http.StatusServiceUnavailable, "7", true, 7 * time.Second, true},
		"a failed status asking beyond a ceiling": {http.StatusServiceUnavailable, "86400", false, 0, false},
		"a success carrying a Retry-After":        {http.StatusOK, "86400", true, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			engine := &closeTrackedEngine{statuses: []int{tc.status}, headers: []http.Header{retryAfterHeader(tc.after)}}
			call := &retryCall{
				cfg:       retryConfig{clock: clocktest.New(retryStart()), ceiling: defaultRetryAfterCeiling},
				next:      engine,
				req:       newRetryRequest(t, t.Context(), http.MethodGet, nil),
				retryable: true,
			}

			_ = call.attempt(t.Context())

			replaced := resilience.Attempt{Number: 1, Err: resilience.NewRefusal("api", resilience.ReasonTimeout)}
			if again := call.retry(replaced); again != tc.again {
				t.Errorf("retry = %t; want %t", again, tc.again)
			}

			if d, ok := call.delay(replaced); d != tc.wait || ok != tc.waits {
				t.Errorf("delay = %v, %t; want %v, %t", d, ok, tc.wait, tc.waits)
			}

			if closed := engine.closed(); !closed[0] || call.held != nil {
				t.Errorf("closed = %v, held %v; want the response closed and not held", closed, call.held)
			}
		})
	}
}

func TestRetryAfterValues(t *testing.T) {
	t.Parallel()

	most := uint64(math.MaxInt64 / int64(time.Second))

	cases := map[string]struct {
		value string
		want  time.Duration
		ok    bool
	}{
		"absent":                    {"", 0, false},
		"blank":                     {"  ", 0, false},
		"unparseable":               {"soon", 0, false},
		"zero seconds":              {"0", 0, true},
		"past date":                 {retryStart().Add(-time.Minute).Format(http.TimeFormat), 0, true},
		"the most seconds":          {strconv.FormatUint(most, 10), time.Duration(most) * time.Second, true},
		"one past the most seconds": {strconv.FormatUint(most+1, 10), math.MaxInt64, true},
		"beyond a uint64":           {"18446744073709551616", math.MaxInt64, true},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := http.Header{}
			if tc.value != "" {
				h.Set("Retry-After", tc.value)
			}

			if d, ok := retryAfter(h, retryStart()); d != tc.want || ok != tc.ok {
				t.Errorf("retryAfter(%q) = %v, %t; want %v, %t", tc.value, d, ok, tc.want, tc.ok)
			}
		})
	}
}

// decide returns a classifier option that decides d for every attempt.
func decide(d RetryDecision) RetryOption {
	return WithRetryClassifier(func(RetryOutcome) (RetryDecision, bool) { return d, true })
}

// decideStatus returns a classifier option that decides d for a response of status code alone.
func decideStatus(code int, d RetryDecision) RetryOption {
	return WithRetryClassifier(func(o RetryOutcome) (RetryDecision, bool) {
		return d, o.Response != nil && o.Response.StatusCode == code
	})
}

func TestRetryClassifierSendsAClassifiedAnswerAgainAfterExactlyItsWait(t *testing.T) {
	t.Parallel()

	const wait = 7 * time.Second

	h, p := newRetryHarness(t, 2, time.Hour)
	engine := &closeTrackedEngine{
		statuses: []int{http.StatusForbidden, http.StatusOK},
		headers:  []http.Header{retryAfterHeader("20")},
	}
	tr := retryChain(t, p, engine, decideStatus(http.StatusForbidden, RetryAfter(wait)))
	done := make(chan int, 1)

	go func() {
		resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
		if err != nil {
			done <- 0

			return
		}

		done <- resp.StatusCode
	}()

	for h.clock.Pending() == 0 {
		time.Sleep(time.Millisecond)
	}

	if closed := engine.closed(); len(closed) != 1 || !closed[0] {
		t.Errorf("closed = %v during the wait; want the 403 closed", closed)
	}

	h.clock.Advance(wait - 1)

	if h.clock.Pending() != 1 {
		t.Error("the wait ended before its time")
	}

	h.clock.Advance(1)

	if status := <-done; status != http.StatusOK {
		t.Errorf("status = %d; want 200", status)
	}

	if delays := h.recordedDelays(); len(delays) != 1 || delays[0] != wait {
		t.Errorf("delays = %v; want [%v]", delays, wait)
	}
}

func TestRetryClassifierDecidesWhetherAPostIsSentAgain(t *testing.T) {
	t.Parallel()

	reset := httpclienttest.Fail(errors.New("reset"))
	unavailable := httpclienttest.Respond(http.StatusServiceUnavailable, "")

	cases := map[string]struct {
		first httpclienttest.Step
		opt   RetryOption
		calls int
	}{
		"classified response":      {unavailable, decideStatus(http.StatusServiceUnavailable, RetryAfter(0)), 2},
		"classified error":         {reset, WithRetryClassifier(func(o RetryOutcome) (RetryDecision, bool) { return RetryAfter(0), o.Err != nil }), 2},
		"unclassified response":    {unavailable, decideStatus(http.StatusForbidden, RetryAfter(0)), 1},
		"unclassified error":       {reset, decideStatus(http.StatusForbidden, RetryAfter(0)), 1},
		"nil classifier":           {unavailable, WithRetryClassifier(nil), 1},
		"negative wait is no wait": {unavailable, decideStatus(http.StatusServiceUnavailable, RetryAfter(-time.Second)), 2},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, p := newRetryHarness(t, 3, time.Hour)
			steps := []httpclienttest.Step{tc.first, httpclienttest.Respond(http.StatusCreated, "")}
			engine := httpclienttest.New(t, steps[:tc.calls]...)

			resp, err := retryChain(t, p, engine, tc.opt).
				RoundTrip(newRetryRequest(t, t.Context(), http.MethodPost, strings.NewReader("x")))
			if err == nil {
				_ = resp.Body.Close()
			}

			if engine.Calls() != tc.calls {
				t.Fatalf("calls = %d; want %d", engine.Calls(), tc.calls)
			}

			if tc.calls == 2 {
				if err != nil || resp.StatusCode != http.StatusCreated || string(engine.Bodies()[1]) != "x" {
					t.Errorf("RoundTrip = %v, %v, second body %q; want 201 and the body sent again", resp, err, engine.Bodies()[1])
				}

				if delays := h.recordedDelays(); len(delays) != 1 || delays[0] != 0 {
					t.Errorf("delays = %v; want one of 0", delays)
				}
			}
		})
	}
}

func TestRetryClassifierIsAskedAboutEveryOutcome(t *testing.T) {
	t.Parallel()

	boom := errors.New("reset")

	_, p := newRetryHarness(t, 3, 0)
	engine := httpclienttest.New(t,
		httpclienttest.Fail(boom),
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusOK, ""))
	req := newRetryRequest(t, t.Context(), http.MethodGet, nil)

	var asked []RetryOutcome

	resp, err := retryChain(t, p, engine, WithRetryClassifier(func(o RetryOutcome) (RetryDecision, bool) {
		asked = append(asked, o)

		return RetryDecision{}, false
	})).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if len(asked) != 3 {
		t.Fatalf("asked %d times; want 3", len(asked))
	}

	for i, o := range asked {
		if o.Request != req || o.Attempt != i+1 || (o.Response == nil) == (o.Err == nil) {
			t.Errorf("outcome %d = %+v; want the request, its number and a response or an error", i+1, o)
		}
	}

	if !errors.Is(asked[0].Err, boom) || asked[2].Response.StatusCode != http.StatusOK {
		t.Errorf("outcomes = %+v; want the reset first and the 200 last", asked)
	}

	if b, err := asked[0].Body(10); b != nil || err != nil {
		t.Errorf("Body of an error = %q, %v; want nothing", b, err)
	}
}

func TestRetryClassifierDecidedErrorReadsAsTheTransportsToThePolicy(t *testing.T) {
	t.Parallel()

	b, err := resilience.FixedBackoff(0)
	if err != nil {
		t.Fatal(err)
	}

	var seen []string

	p, err := resilience.NewRetry("api", resilience.RetryConfig{MaxAttempts: 2, Backoff: b},
		resilience.WithListener(func(e resilience.Event) {
			if e.Kind == resilience.EventAttemptFinished && e.Err != nil {
				seen = append(seen, e.Err.Error())
			}
		}))
	if err != nil {
		t.Fatal(err)
	}

	engine := httpclienttest.New(t, httpclienttest.Fail(errors.New("reset")))

	if _, err := retryChain(t, p, engine, decide(DoNotRetry())).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil)); err == nil {
		t.Fatal("RoundTrip succeeded; want the transport's error")
	}

	if len(seen) != 1 || seen[0] != "reset" {
		t.Errorf("errors seen by the listener = %q; want the transport's text", seen)
	}
}

func TestRetryClassifierBackoffIgnoresRetryAfterAndTheLimitsOnAWait(t *testing.T) {
	t.Parallel()

	h, p := newRetryHarness(t, 2, 2*time.Hour)
	engine := &closeTrackedEngine{
		statuses: []int{http.StatusServiceUnavailable, http.StatusOK},
		headers:  []http.Header{retryAfterHeader("1")},
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()

	tr := retryChain(t, p, engine, decideStatus(http.StatusServiceUnavailable, RetryWithBackoff()))

	resp, err := h.roundTrip(tr, newRetryRequest(t, ctx, http.MethodGet, nil), time.Hour)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("RoundTrip = %v, %v; want 200", resp, err)
	}

	if delays := h.recordedDelays(); len(delays) != 1 || delays[0] != 2*time.Hour {
		t.Errorf("delays = %v; want the policy's 2h", delays)
	}
}

func TestRetryClassifierDoesNotRetryReturnsWhatTheAttemptEndedWith(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable}}

	resp, err := retryChain(t, p, engine, decide(DoNotRetry())).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable || engine.closed()[0] {
		t.Errorf("RoundTrip = %v, %v; want the 503 open", resp, err)
	}

	boom := errors.New("reset")
	failing := httpclienttest.New(t, httpclienttest.Fail(boom))

	resp, err = retryChain(t, p, failing, decide(DoNotRetry())).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != boom || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want the transport's own error", resp, err)
	}
}

func TestRetryClassifierCannotOverrideARefusalOrAConfigurationError(t *testing.T) {
	t.Parallel()

	for name, cause := range map[string]error{
		"refusal":              resilience.NewRefusal("bulkhead", resilience.ReasonBulkheadFull),
		"policy configuration": resilience.NewConfigError("api", "MaxAttempts", "bad"),
		"client configuration": &ConfigError{Field: "Host", Reason: "bad"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, p := newRetryHarness(t, 3, 0)
			engine := httpclienttest.New(t, httpclienttest.Fail(cause))

			resp, err := retryChain(t, p, engine, decide(RetryAfter(0))).
				RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
			if err != cause || resp != nil || engine.Calls() != 1 {
				t.Errorf("RoundTrip = %v, %v after %d calls; want %v after 1", resp, err, engine.Calls(), cause)
			}
		})
	}
}

func TestRetryClassifierCannotOverrideARequestThatIsSentOnce(t *testing.T) {
	t.Parallel()

	once := newRetryRequest(t, t.Context(), http.MethodPut, nil)
	once.Body = io.NopCloser(strings.NewReader("once"))

	for name, req := range map[string]*http.Request{
		"body without GetBody": once,
		"trailers":             newRetryTrailerRequest(t, t.Context()),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, p := newRetryHarness(t, 3, 0)
			engine := &closeTrackedEngine{statuses: []int{http.StatusForbidden}}

			resp, err := retryChain(t, p, engine, decide(RetryAfter(0))).RoundTrip(req)
			if err != nil || resp.StatusCode != http.StatusForbidden {
				t.Fatalf("RoundTrip = %v, %v; want the 403", resp, err)
			}

			if closed := engine.closed(); len(closed) != 1 || closed[0] {
				t.Errorf("closed = %v; want the one 403 open", closed)
			}
		})
	}
}

func TestRetryClassifierCannotOverrideAnEndedContext(t *testing.T) {
	t.Parallel()

	_, p := newRetryHarness(t, 3, 0)
	engine := &closeTrackedEngine{statuses: []int{http.StatusForbidden}}
	ctx, cancel := context.WithCancel(t.Context())

	resp, err := retryChain(t, p, engine, WithRetryClassifier(func(RetryOutcome) (RetryDecision, bool) {
		cancel()

		return RetryAfter(0), true
	})).RoundTrip(newRetryRequest(t, ctx, http.MethodGet, nil))
	if !errors.Is(err, context.Canceled) || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want context.Canceled", resp, err)
	}

	if closed := engine.closed(); len(closed) != 1 || !closed[0] {
		t.Errorf("closed = %v; want the one response closed", closed)
	}
}

func TestRetryClassifierAnswerIsAFailureToThePolicyAndReturnedWhenAttemptsRunOut(t *testing.T) {
	t.Parallel()

	_, retry := newRetryHarness(t, 2, 0)
	breaker := newBreaker(t, breakerConfig())

	composed, err := resilience.Compose(retry, breaker)
	if err != nil {
		t.Fatal(err)
	}

	engine := &closeTrackedEngine{statuses: []int{http.StatusOK, http.StatusOK}}

	resp, err := retryChain(t, composed, engine, decide(RetryAfter(0))).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("RoundTrip = %v, %v; want the last 200", resp, err)
	}

	if closed := engine.closed(); len(closed) != 2 || !closed[0] || closed[1] {
		t.Errorf("closed = %v; want the first closed and the last open", closed)
	}

	if breaker.State() != resilience.StateOpen {
		t.Errorf("circuit = %v; want open after two answers decided to be retried", breaker.State())
	}
}

func TestRetryClassifierFailedStatusNotRetriedCountsAsAFailure(t *testing.T) {
	t.Parallel()

	_, retry := newRetryHarness(t, 3, 0)
	breaker := newBreaker(t, breakerConfig())

	composed, err := resilience.Compose(retry, breaker)
	if err != nil {
		t.Fatal(err)
	}

	engine := &closeTrackedEngine{statuses: []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable}}
	tr := retryChain(t, composed, engine, decide(DoNotRetry()))

	for range 2 {
		if _, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil)); err != nil {
			t.Fatal(err)
		}
	}

	if breaker.State() != resilience.StateOpen {
		t.Errorf("circuit = %v; want open after two 503s", breaker.State())
	}
}

func TestRetryClassifierWaitLimits(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		wait     time.Duration
		opts     []RetryOption
		deadline time.Duration
		retried  bool
	}{
		"at the ceiling":      {wait: 30 * time.Second, retried: true},
		"above the ceiling":   {wait: 30*time.Second + 1},
		"no ceiling":          {wait: 24 * time.Hour, opts: []RetryOption{WithRetryAfterCeiling(-1)}, retried: true},
		"within the deadline": {wait: time.Second, deadline: time.Hour, retried: true},
		"past the deadline":   {wait: 2 * time.Hour, opts: []RetryOption{WithRetryAfterCeiling(-1)}, deadline: time.Hour},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			if tc.deadline > 0 {
				var cancel context.CancelFunc

				ctx, cancel = context.WithTimeout(ctx, tc.deadline)
				defer cancel()
			}

			h, p := newRetryHarness(t, 2, 0)
			engine := &closeTrackedEngine{statuses: []int{http.StatusForbidden, http.StatusOK}}
			opts := append([]RetryOption{WithRetryClock(h.clock), decideStatus(http.StatusForbidden, RetryAfter(tc.wait))}, tc.opts...)

			resp, err := h.roundTrip(retryChain(t, p, engine, opts...), newRetryRequest(t, ctx, http.MethodGet, nil), 24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}

			closed, delays := engine.closed(), h.recordedDelays()

			if tc.retried {
				if resp.StatusCode != http.StatusOK || len(delays) != 1 || delays[0] != tc.wait {
					t.Errorf("status %d, delays %v; want 200 after %v", resp.StatusCode, delays, tc.wait)
				}

				return
			}

			if resp.StatusCode != http.StatusForbidden || len(closed) != 1 || closed[0] || len(delays) != 0 {
				t.Errorf("status %d, closed %v, delays %v; want the 403 open at once", resp.StatusCode, closed, delays)
			}
		})
	}
}

func TestRetryClassifierWaitAboveTheCeilingReturnsTheError(t *testing.T) {
	t.Parallel()

	boom := errors.New("reset")

	_, p := newRetryHarness(t, 3, 0)
	engine := httpclienttest.New(t, httpclienttest.Fail(boom))

	resp, err := retryChain(t, p, engine, decide(RetryAfter(time.Hour))).
		RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != boom || resp != nil {
		t.Errorf("RoundTrip = %v, %v; want the transport's own error", resp, err)
	}
}

func TestRetryClassifierLeavesTheBodyWhole(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		limits []int64
		want   string
	}{
		"part":        {[]int64{4}, "payl"},
		"all":         {[]int64{100}, "payload"},
		"none":        {[]int64{0}, ""},
		"more in two": {[]int64{2, 5}, "paylo"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, p := newRetryHarness(t, 3, 0)
			engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, "payload"))

			var got string

			resp, err := retryChain(t, p, engine, WithRetryClassifier(func(o RetryOutcome) (RetryDecision, bool) {
				for _, limit := range tc.limits {
					b, err := o.Body(limit)
					if err != nil {
						t.Error(err)
					}

					got = string(b)
					clear(b)
				}

				return RetryDecision{}, false
			})).RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = resp.Body.Close() }()

			whole, err := io.ReadAll(resp.Body)
			if err != nil || string(whole) != "payload" || got != tc.want {
				t.Errorf("Body = %q, then read %q, %v; want %q, then the payload", got, whole, err, tc.want)
			}
		})
	}
}

// failOnceReader is a reader that fails with err on its first Read and ends on every later one.
type failOnceReader struct {
	err error
}

func (r *failOnceReader) Read([]byte) (int, error) {
	err := r.err
	r.err = io.EOF

	return 0, err
}

func TestRetryOutcomeBodyKeepsAReadErrorTheWriteSideAndTheClose(t *testing.T) {
	t.Parallel()

	boom := errors.New("cut")
	closed := 0
	inner := &halfCloseSideBody{writeSideBody: writeSideBody{
		Reader: io.MultiReader(strings.NewReader("head"), &failOnceReader{err: boom}),
	}}
	resp := &http.Response{Body: onClose(inner, func() { closed++ })}
	outcome := RetryOutcome{Response: resp}

	if b, err := outcome.Body(100); string(b) != "head" || !errors.Is(err, boom) {
		t.Errorf("Body = %q, %v; want the head and the read error", b, err)
	}

	if b, err := io.ReadAll(resp.Body); string(b) != "head" || !errors.Is(err, boom) {
		t.Errorf("read afterwards = %q, %v; want the head and the read error", b, err)
	}

	cw, ok := resp.Body.(closeWriter)
	if !ok {
		t.Fatal("the body lost CloseWrite")
	}

	if err := cw.CloseWrite(); err != nil || inner.halfClosed != 1 {
		t.Errorf("CloseWrite = %v, half-closed %d times; want nil, 1", err, inner.halfClosed)
	}

	_ = resp.Body.Close()

	if closed != 1 {
		t.Errorf("close hook ran %d times; want 1", closed)
	}
}

func TestRetryOutcomeBodyErrorQuotesNothingTheServerSent(t *testing.T) {
	t.Parallel()

	cause := errors.New("malformed MIME header line: Set-Cookie session=hunter2")
	resp := &http.Response{Body: io.NopCloser(&failOnceReader{err: cause})}
	outcome := RetryOutcome{Response: resp}

	if _, err := outcome.Body(100); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("Body error = %v; want one that quotes nothing the server sent", err)
	}

	if _, err := io.ReadAll(resp.Body); !errors.Is(err, cause) {
		t.Errorf("read afterwards = %v; want the read error", err)
	}
}

func TestRetryFilterByAppliesAClassifier(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusForbidden, ""),
		httpclienttest.Respond(http.StatusOK, ""))

	f, err := RetryFilterBy(retrySet(t), func(*http.Request) string { return "api" },
		decideStatus(http.StatusForbidden, RetryAfter(0)))
	if err != nil {
		t.Fatal(err)
	}

	tr, err := NewChain(engine, f)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := tr.RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
	if err != nil || resp.StatusCode != http.StatusOK || engine.Calls() != 2 {
		t.Errorf("RoundTrip = %v, %v after %d calls; want 200 after 2", resp, err, engine.Calls())
	}
}

// stalledReader is a reader whose reads block until ctx ends and then fail.
type stalledReader struct {
	ctx context.Context
}

func (r *stalledReader) Read([]byte) (int, error) {
	<-r.ctx.Done()

	return 0, r.ctx.Err()
}

func TestRetryClassifierIsBoundedByATimeoutComposedIntoThePolicy(t *testing.T) {
	t.Parallel()

	h, p := composeRetryTimeout(t, 3, time.Second)

	var (
		calls atomic.Int32
		body  *closeTrackedBody
	)

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)

		body = &closeTrackedBody{Reader: &stalledReader{ctx: req.Context()}}

		return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: body, Request: req}, nil
	})

	tr := retryChain(t, p, engine, WithRetryClassifier(func(o RetryOutcome) (RetryDecision, bool) {
		if o.Response == nil {
			return RetryDecision{}, false
		}

		if _, err := o.Body(10); err == nil {
			t.Error("Body of a stalled response succeeded")
		}

		return RetryAfter(0), true
	}))

	resp, err := h.roundTrip(tr, newRetryRequest(t, t.Context(), http.MethodPost, strings.NewReader("x")), time.Second)

	var refusal *resilience.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout || resp != nil {
		t.Fatalf("RoundTrip = %v, %v; want a timeout refusal", resp, err)
	}

	// The decision belongs to the answer the timeout replaced, so the POST is not sent again.
	if calls.Load() != 1 || !body.closed.Load() {
		t.Errorf("calls %d, body closed %t; want 1, true", calls.Load(), body.closed.Load())
	}
}

func TestRetryClassifierDoNotRetryHoldsWhenATimeoutEndsTheAttemptWhileItDecides(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		decides func(RetryOutcome) bool
		asked   int32
	}{
		"decided on the response": {func(o RetryOutcome) bool { return o.Response != nil }, 1},
		"decided on the timeout":  {func(o RetryOutcome) bool { return errors.Is(o.Err, context.DeadlineExceeded) }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, p := composeRetryTimeout(t, 3, time.Second)

			var sent, asked atomic.Int32

			engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
				sent.Add(1)

				body := &closeTrackedBody{Reader: &stalledReader{ctx: req.Context()}}

				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body, Request: req}, nil
			})

			tr := retryChain(t, p, engine, WithRetryClassifier(func(o RetryOutcome) (RetryDecision, bool) {
				asked.Add(1)

				_, _ = o.Body(10)

				return DoNotRetry(), tc.decides(o)
			}))

			resp, err := h.roundTrip(tr, newRetryRequest(t, t.Context(), http.MethodGet, nil), time.Second)

			var refusal *resilience.RefusalError
			if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout || resp != nil {
				t.Fatalf("RoundTrip = %v, %v; want a timeout refusal", resp, err)
			}

			if sent.Load() != 1 || asked.Load() != tc.asked {
				t.Errorf("sent %d times, classifier asked %d times; want 1, %d", sent.Load(), asked.Load(), tc.asked)
			}
		})
	}
}

func TestRetryCallAttemptWhoseOperationEndsDuringClassificationFailsWithItsCause(t *testing.T) {
	t.Parallel()

	stopped := errors.New("operation ended")
	opCtx, cancelOp := context.WithCancelCause(t.Context())
	engine := &closeTrackedEngine{statuses: []int{http.StatusOK}}
	call := &retryCall{
		cfg: retryConfig{classify: func(RetryOutcome) (RetryDecision, bool) {
			cancelOp(stopped)

			return RetryAfter(0), true
		}},
		next: engine,
		req:  newRetryRequest(t, t.Context(), http.MethodGet, nil),
	}

	if err := call.attempt(opCtx); err != stopped || call.held != nil || !engine.closed()[0] {
		t.Errorf("attempt = %v, held %v, closed %v; want the cause and the response closed", err, call.held, engine.closed())
	}
}

func TestRetryCallAttemptWhoseRequestEndsDuringClassificationFailsWithItsError(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	engine := &closeTrackedEngine{statuses: []int{http.StatusOK}}
	call := &retryCall{
		cfg: retryConfig{classify: func(RetryOutcome) (RetryDecision, bool) {
			cancel()

			return RetryAfter(0), true
		}},
		next: engine,
		req:  newRetryRequest(t, ctx, http.MethodGet, nil),
	}

	// The operation's context has not heard of the end of the request's.
	if err := call.attempt(t.Context()); err != context.Canceled || call.held != nil || !engine.closed()[0] {
		t.Errorf("attempt = %v, held %v, closed %v; want context.Canceled and the response closed", err, call.held, engine.closed())
	}
}

func TestRetryCallAttemptWithoutAResponseWhoseContextEndsDuringClassification(t *testing.T) {
	t.Parallel()

	stopped := errors.New("operation ended")
	left := fmt.Errorf("send: %w", context.Canceled)

	for name, tc := range map[string]struct {
		sendErr error
		request bool
		want    error
	}{
		"failed send, operation ends":                        {sendErr: errors.New("reset"), want: stopped},
		"nil response, operation ends":                       {want: stopped},
		"failed send, request ends":                          {sendErr: errors.New("reset"), request: true, want: context.Canceled},
		"nil response, request ends":                         {request: true, want: context.Canceled},
		"failed send with the request's error, request ends": {sendErr: left, request: true, want: left},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			opCtx, cancelOp := context.WithCancelCause(t.Context())
			defer cancelOp(nil)

			call := &retryCall{
				cfg: retryConfig{classify: func(RetryOutcome) (RetryDecision, bool) {
					if tc.request {
						cancel()
					} else {
						cancelOp(stopped)
					}

					return RetryAfter(0), true
				}},
				next: TransportFunc(func(*http.Request) (*http.Response, error) { return nil, tc.sendErr }),
				req:  newRetryRequest(t, ctx, http.MethodGet, nil),
			}

			if err := call.attempt(opCtx); err != tc.want {
				t.Errorf("attempt = %#v; want %#v itself", err, tc.want)
			}
		})
	}
}

func TestRetryCallAttemptWhoseOperationEndsBeforeItsResponseFailsWithItsCause(t *testing.T) {
	t.Parallel()

	stopped := errors.New("operation ended")

	for name, request := range map[string]bool{"operation alone": false, "with the request": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)

			opCtx, cancelOp := context.WithCancelCause(ctx)
			defer cancelOp(nil)

			engine := &closeTrackedEngine{statuses: []int{http.StatusOK}}
			call := &retryCall{
				next: TransportFunc(func(req *http.Request) (*http.Response, error) {
					if request {
						cancel(stopped)
					} else {
						cancelOp(stopped)
					}

					return engine.RoundTrip(req)
				}),
				req: newRetryRequest(t, ctx, http.MethodGet, nil),
			}

			err := call.attempt(opCtx)
			if !errors.Is(err, stopped) || call.held != nil || !engine.closed()[0] {
				t.Errorf("attempt = %v, held %v, closed %v; want the cause and the response closed", err, call.held, engine.closed())
			}

			// A composed breaker leaves a caller's cancellation uncounted by the context's own error.
			if errors.Is(err, context.Canceled) != request {
				t.Errorf("attempt = %v; matches context.Canceled %t, want %t", err, !request, request)
			}
		})
	}
}

func TestRetryClassifierCallerCancellationIsNotAFailureToAComposedBreaker(t *testing.T) {
	t.Parallel()

	_, retry := newRetryHarness(t, 3, 0)
	breaker := newBreaker(t, breakerConfig())

	composed, err := resilience.Compose(retry, breaker)
	if err != nil {
		t.Fatal(err)
	}

	engine := &closeTrackedEngine{statuses: []int{http.StatusOK, http.StatusOK}}
	userLeft := errors.New("user left")

	// As many cancelled requests as the breaker needs to open, were they counted as failures.
	for i := range 2 {
		ctx, cancel := context.WithCancelCause(t.Context())
		tr := retryChain(t, composed, engine, WithRetryClassifier(func(RetryOutcome) (RetryDecision, bool) {
			cancel(userLeft)

			return RetryAfter(0), true
		}))

		resp, err := tr.RoundTrip(newRetryRequest(t, ctx, http.MethodGet, nil))
		if !errors.Is(err, context.Canceled) || resp != nil {
			t.Errorf("RoundTrip = %v, %v; want context.Canceled", resp, err)
		}

		if closed := engine.closed(); len(closed) != i+1 || !closed[i] {
			t.Errorf("closed = %v; want every response closed", closed)
		}
	}

	if breaker.State() != resilience.StateClosed {
		t.Errorf("circuit = %v; want closed after cancelled requests", breaker.State())
	}
}

// cancelInFlight sends a GET through tr to a server that is still answering when the request's context
// ends with cause, and returns the error. tr's innermost Transport is an Engine.
func cancelInFlight(t *testing.T, tr Transport, cause error) error {
	t.Helper()

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		cancel(cause)
		<-r.Context().Done()
	}))
	defer srv.Close()

	resp, err := roundTripPromptly(t, ctx, tr, srv.URL)
	if resp != nil {
		t.Errorf("response = %v; want none for a request ended in flight", resp)
	}

	return err
}

// checkCancelledBy fails the test unless err is the *url.Error of a send its caller cancelled with
// cause.
func checkCancelledBy(t *testing.T, err, cause error) {
	t.Helper()

	var urlErr *url.Error
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || !errors.As(err, &urlErr) {
		t.Errorf("err = %v; want a *url.Error matching context.Canceled and %q", err, cause)
	}
}

func TestRetryFilterCallerCancellationInFlightIsNotAFailureToAComposedBreaker(t *testing.T) {
	t.Parallel()

	for name, opts := range map[string][]RetryOption{
		"no classifier": nil,
		"classifier":    {decide(RetryAfter(0))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, retry := newRetryHarness(t, 3, 0)
			breaker := newBreaker(t, breakerConfig())

			composed, err := resilience.Compose(retry, breaker)
			if err != nil {
				t.Fatal(err)
			}

			tr := retryChain(t, composed, NewEngine(RedirectPolicy{}), opts...)
			userLeft := errors.New("user left")

			// As many cancelled requests as the breaker needs to open, were they counted as failures.
			for range 2 {
				checkCancelledBy(t, cancelInFlight(t, tr, userLeft), userLeft)
			}

			if s := breaker.State(); s != resilience.StateClosed {
				t.Errorf("circuit = %v; want closed after cancelled requests", s)
			}
		})
	}
}

// roundTripPromptly sends a GET of url under ctx through tr, and fails the test when that takes longer
// than a silent peer can excuse.
func roundTripPromptly(t *testing.T, ctx context.Context, tr Transport, url string) (*http.Response, error) {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	type result struct {
		resp *http.Response
		err  error
	}

	done := make(chan result, 1)

	go func() {
		resp, err := tr.RoundTrip(req)
		done <- result{resp, err}
	}()

	select {
	case r := <-done:
		return r.resp, r.err
	case <-time.After(2 * time.Second):
		t.Fatal("RoundTrip blocked on a silent peer")

		return nil, nil
	}
}

// awaitClosed fails the test unless the client closes a connection of an upgradeServer.
func awaitClosed(t *testing.T, closed <-chan struct{}) {
	t.Helper()

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Error("the upgraded connection was not closed")
	}
}

func TestRetryClassifierReadsNothingOfASilentUpgrade(t *testing.T) {
	t.Parallel()

	timeout, err := resilience.NewTimeout("api", time.Second)
	if err != nil {
		t.Fatal(err)
	}

	inner, err := TimeoutFilter(timeout)
	if err != nil {
		t.Fatal(err)
	}

	_, retry := newRetryHarness(t, 1, 0)

	composed, err := resilience.Compose(retry, timeout)
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		policy  resilience.Policy
		filters []Filter
	}{
		"no timeout":                         {policy: retry},
		"a TimeoutFilter inside":             {policy: retry, filters: []Filter{inner}},
		"a timeout composed into the policy": {policy: composed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			url, closed := upgradeServer(t)

			engine, err := NewChain(NewClientEngine(&http.Client{}), tc.filters...)
			if err != nil {
				t.Fatal(err)
			}

			var (
				head    []byte
				readErr error
			)

			tr := retryChain(t, tc.policy, engine, WithRetryClassifier(func(o RetryOutcome) (RetryDecision, bool) {
				head, readErr = o.Body(10)

				return DoNotRetry(), true
			}))

			// The request has no deadline, so a Body that reads the connection blocks for good.
			resp, err := roundTripPromptly(t, t.Context(), tr, url)
			if err != nil {
				t.Fatal(err)
			}

			if resp.StatusCode != http.StatusSwitchingProtocols || head != nil || readErr != nil {
				t.Errorf("status %d, Body = %q, %v; want 101 and nothing read", resp.StatusCode, head, readErr)
			}

			closeQuietly(resp.Body)
			awaitClosed(t, closed)
		})
	}
}

func TestRetryClassifierRetriesASilentUpgradeItDidNotRead(t *testing.T) {
	t.Parallel()

	url, closed := upgradeServer(t)
	_, p := newRetryHarness(t, 2, 0)

	resp, err := roundTripPromptly(t, t.Context(), retryChain(t, p, NewClientEngine(&http.Client{}), decide(RetryAfter(0))), url)
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuietly(resp.Body)

	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Errorf("status = %d; want the 101 of the last attempt", resp.StatusCode)
	}

	awaitClosed(t, closed)
}

func TestRetryClassifierLeavesAnUpgradeUsableAfterThePolicyReturns(t *testing.T) {
	t.Parallel()

	// The timeout ends the operation's context as the policy returns.
	_, p := composeRetryTimeout(t, 2, time.Second)

	// The deadline bounds the reads below.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	tr := retryChain(t, p, NewClientEngine(&http.Client{}), WithRetryClassifier(func(RetryOutcome) (RetryDecision, bool) {
		return RetryDecision{}, false
	}))

	resp, err := roundTripPromptly(t, ctx, tr, halfCloseServer(t))
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuietly(resp.Body)

	body, ok := resp.Body.(interface {
		io.ReadWriteCloser
		CloseWrite() error
	})
	if !ok {
		t.Fatalf("body %T does not implement io.ReadWriteCloser and CloseWrite", resp.Body)
	}

	// A context's AfterFunc runs in its own goroutine; give a close it wrongly starts time to land.
	time.Sleep(20 * time.Millisecond)

	if _, err := io.WriteString(body, "ping"); err != nil {
		t.Fatalf("Write: %v", err)
	}

	if err := body.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}

	if got, err := io.ReadAll(body); err != nil || string(got) != "got ping" {
		t.Errorf("read %q, %v; want %q", got, err, "got ping")
	}
}

func TestRetryFilterRetriesPastAStalledBody(t *testing.T) {
	t.Parallel()

	timeout, err := resilience.NewTimeout("api", time.Second)
	if err != nil {
		t.Fatal(err)
	}

	_, retry := newRetryHarness(t, 2, 0)

	composed, err := resilience.Compose(retry, timeout)
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		policy resilience.Policy
		opts   []RetryOption
	}{
		"no timeout":                         {policy: retry},
		"a timeout composed into the policy": {policy: composed},
		"a classifier": {
			policy: composed,
			opts:   []RetryOption{decideStatus(http.StatusServiceUnavailable, RetryAfter(0))},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 1 {
					return
				}

				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = http.NewResponseController(w).Flush()

				// The body never comes; the handler ends when the client closes the connection.
				<-r.Context().Done()
			}))
			t.Cleanup(srv.Close)

			resp, err := roundTripPromptly(t, t.Context(), retryChain(t, tc.policy, NewClientEngine(srv.Client()), tc.opts...), srv.URL)
			if err != nil {
				t.Fatal(err)
			}

			defer closeQuietly(resp.Body)

			if resp.StatusCode != http.StatusOK || calls.Load() != 2 {
				t.Errorf("status %d after %d calls; want 200 after 2", resp.StatusCode, calls.Load())
			}
		})
	}
}

func TestRetryFilterReusesTheConnectionOfADiscardedResponse(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "busy")
		}
	}))
	t.Cleanup(srv.Close)

	idle := make(chan error, 2)
	reused := make(chan bool, 2)
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		PutIdleConn: func(err error) { idle <- err },
		GotConn:     func(info httptrace.GotConnInfo) { reused <- info.Reused },
	})

	engine := NewClientEngine(srv.Client())
	_, p := newRetryHarness(t, 2, 0)

	// net/http returns the connection to its pool in the background after the close, so the second
	// attempt waits for that, as a backoff would.
	tr := retryChain(t, p, TransportFunc(func(req *http.Request) (*http.Response, error) {
		if Attempt(req.Context()) == 2 {
			select {
			case err := <-idle:
				if err != nil {
					t.Errorf("PutIdleConn = %v; want the connection kept", err)
				}
			case <-time.After(time.Second):
				t.Error("the connection of the discarded response was not kept")
			}
		}

		return engine.RoundTrip(req)
	}))

	resp, err := roundTripPromptly(t, ctx, tr, srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuietly(resp.Body)

	if first, second := <-reused, <-reused; resp.StatusCode != http.StatusOK || first || !second {
		t.Errorf("status %d, connections reused %t, %t; want 200, false, true", resp.StatusCode, first, second)
	}
}

func TestRetryFilterSendsARefusedRedirectOnce(t *testing.T) {
	t.Parallel()

	var handled atomic.Int64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled.Add(1)
		http.Redirect(w, r, "http://other.invalid/", http.StatusFound)
	}))
	t.Cleanup(server.Close)

	_, p := newRetryHarness(t, 3, 0)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := retryChain(t, p, NewEngine(RedirectPolicy{})).RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}

	var refused *RedirectHostError
	if !errors.As(err, &refused) {
		t.Errorf("err = %v; want a *RedirectHostError", err)
	}

	if got := handled.Load(); got != 1 {
		t.Errorf("server handled %d requests; want 1", got)
	}
}

func TestRetryFilterDoesNotRetryARefusedRedirect(t *testing.T) {
	t.Parallel()

	causes := map[string]error{
		"host":   &RedirectHostError{},
		"scheme": &RedirectSchemeError{},
		"body":   &RedirectBodyError{},
		"limit":  &RedirectLimitError{},
	}
	classifiers := map[string][]RetryOption{
		"by the rules":    nil,
		"by a classifier": {decide(RetryAfter(0))},
	}

	for name, cause := range causes {
		for by, opts := range classifiers {
			t.Run(name+" "+by, func(t *testing.T) {
				t.Parallel()

				_, p := newRetryHarness(t, 3, 0)
				wrapped := &url.Error{Op: "Get", URL: "http://example.test/", Err: cause}
				engine := httpclienttest.New(t, httpclienttest.Fail(wrapped))

				resp, err := retryChain(t, p, engine, opts...).
					RoundTrip(newRetryRequest(t, t.Context(), http.MethodGet, nil))
				if !errors.Is(err, cause) || resp != nil || engine.Calls() != 1 {
					t.Errorf("RoundTrip = %v, %v after %d calls; want %v after 1", resp, err, engine.Calls(), cause)
				}
			})
		}
	}
}
