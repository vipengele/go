package httpclient

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/resilience"
)

// defaultRetryAfterCeiling is the longest Retry-After a retry Filter waits when no ceiling is set.
const defaultRetryAfterCeiling = 30 * time.Second

// retryConfig holds the settings RetryOptions change.
type retryConfig struct {
	clock   clock.Clock
	ceiling time.Duration
}

// A RetryOption adjusts a retry Filter.
type RetryOption func(*retryConfig)

// WithRetryClock sets the clock a retry Filter measures a Retry-After date against. The default is
// clock.System(); a nil c keeps it. The waits between attempts are the policy's, on its own clock.
func WithRetryClock(c clock.Clock) RetryOption {
	return func(cfg *retryConfig) {
		if c != nil {
			cfg.clock = c
		}
	}
}

// WithRetryAfterCeiling sets the longest Retry-After a retry Filter waits. A response asking for a
// longer wait is not retried and is returned as it is. A d of 0 selects the default, 30 seconds,
// and a negative d sets no ceiling.
func WithRetryAfterCeiling(d time.Duration) RetryOption {
	return func(cfg *retryConfig) {
		if d == 0 {
			d = defaultRetryAfterCeiling
		}

		cfg.ceiling = d
	}
}

// retryPolicy returns the retry policy that sends req.
type retryPolicy func(req *http.Request) (resilience.Policy, error)

// RetryFilter returns a Filter, placed at OrderRetry, that sends each request
// through one call of p's Do, each call of the operation sending one attempt. p is what
// resilience.NewRetry returned, or a policy a resilience.PolicySet holds for the retry kind. It
// returns a *ConfigError when p is nil, or when p is one of resilience's exported policies of
// another kind: a *resilience.Bulkhead, *resilience.CircuitBreaker or *resilience.RateLimiter, or a
// policy with a Deadline method, such as a timeout. resilience exports no retry type, so any other
// policy, including a resilience.Compose of several policies or a caller's wrapper around one, is
// not checked and is used as the retry policy; each request then runs through one call of its Do.
//
// The Filter is named "<name>/retry" for a p named <name>, or p's name when it already ends in
// "/retry", as a resilience.PolicySet names its policies, so a policy of another kind
// sharing p's name keeps its own Filter in the chain.
//
// The Filter replaces, for each request, the predicate and the delay hook of p (see
// resilience.WithRetryPredicate and resilience.WithRetryDelay); the attempts and the backoff stay
// p's. An attempt fails with an error from the Transport it wraps, or with a response of status
// 5xx, 408 or 429. A failed attempt is retried only when all of these hold:
//
//   - the method is GET, HEAD, OPTIONS, TRACE, PUT or DELETE, or the request carries an
//     Idempotency-Key header or the Idempotent attribute set to true;
//   - the request has no body, or a GetBody that opens it again;
//   - the request declares no trailers: its Trailer field is nil;
//   - the error is not a *resilience.RefusalError other than a timeout, a *resilience.ConfigError
//     or a *ConfigError;
//   - the request's context has not ended;
//   - the response asks, with Retry-After, for no wait longer than the ceiling
//     (WithRetryAfterCeiling).
//
// The wait before a retry is the failed response's Retry-After, in seconds or as an HTTP date on
// the Filter's clock (WithRetryClock), a date in the past counting as no wait; without one it is
// p's backoff. Each attempt is a clone of the request whose context records its number (Attempt),
// with a body from GetBody after the first. The send of an attempt is bounded by the context p
// passes to its operation as well as by the request's, so a timeout composed into p bounds each
// attempt it wraps, and an attempt it cuts short fails with its refusal; the response body, once
// returned, is bounded by the request's context alone.
//
// When the attempts run out, or a failed response is not retried, the Filter returns that response
// with a nil error, so the terminals report its status. Otherwise it returns the response of the
// attempt that succeeded, or the error and a nil response; every other response it received is
// drained and closed. It records the number of attempts it made under Attempts in the request's
// Attributes.
func RetryFilter(p resilience.Policy, opts ...RetryOption) (Filter, error) {
	p, err := asRetryPolicy(p)
	if err != nil {
		return nil, err
	}

	return newRetryFilter(filterName(p.Name(), "retry"), func(*http.Request) (resilience.Policy, error) { return p, nil }, opts), nil
}

// RetryFilterBy returns a Filter, named "retry" and placed at OrderRetry, that sends each request
// as RetryFilter does, through the retry policy set holds under namer's name for the request,
// resolved with resilience.Get when the request is sent. A request whose name is empty, or whose
// policy Get refuses, fails with Get's error and is not sent. It returns a *ConfigError when set or
// namer is nil.
func RetryFilterBy(set *resilience.PolicySet, namer func(*http.Request) string, opts ...RetryOption) (Filter, error) {
	if set == nil {
		return nil, &ConfigError{Field: "PolicySet", Reason: "is nil"}
	}

	if namer == nil {
		return nil, &ConfigError{Field: "Namer", Reason: "is nil"}
	}

	return newRetryFilter("retry", func(req *http.Request) (resilience.Policy, error) {
		p, err := resilience.Get[resilience.RetryConfig](set, namer(req))
		if err != nil {
			return nil, err
		}

		return asRetryPolicy(p)
	}, opts), nil
}

// asRetryPolicy returns p, and a *ConfigError when p is nil or of a kind other than retry.
// resilience exports no retry type, so the kinds it does export are refused by elimination and
// any other policy is taken as a retry policy.
func asRetryPolicy(p resilience.Policy) (resilience.Policy, error) {
	if p == nil {
		return nil, &ConfigError{Field: "Policy", Reason: "is nil"}
	}

	switch p.(type) {
	case *resilience.Bulkhead, *resilience.CircuitBreaker, *resilience.RateLimiter, resilience.Deadliner:
		return nil, &ConfigError{Field: "Policy", Reason: "is not a retry policy"}
	}

	return p, nil
}

// newRetryFilter returns the retry Filter called name, which sends each request through the
// policy that policy resolves for it.
func newRetryFilter(name string, policy retryPolicy, opts []RetryOption) Filter {
	cfg := retryConfig{clock: clock.System(), ceiling: defaultRetryAfterCeiling}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	return NewFilter(name, OrderRetry, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			p, err := policy(req)
			if err != nil {
				closeRequestBody(req)

				return nil, err
			}

			// A body declaring trailers sets their values on req's Trailer map at its end, while
			// net/http may still be sending it after the attempt returns, so the request is sent
			// once: a further attempt would clone the map as the first one writes it. The decision
			// reads req's own field: the context marker declaresTrailers prefers is written by the
			// Engine below this Filter, so one inherited from an outer request would misclassify req.
			trailers := req.Trailer != nil
			call := &retryCall{cfg: cfg, next: next, req: req, retryable: !trailers && retryableRequest(req), trailers: trailers}

			return call.run(p)
		})
	})
}

// attemptStatusError is the error of an attempt that received a response of a failed status. It
// stays inside the Filter: the response itself is what the Filter returns.
type attemptStatusError struct {
	code int
}

func (e attemptStatusError) Error() string {
	return fmt.Sprintf("httpclient: attempt received status %d", e.code)
}

// retryCall is the state of one request through a retry Filter. The response of the latest
// attempt is held until the next attempt starts, the delay before it runs, or the call ends.
type retryCall struct {
	cfg       retryConfig
	next      Transport
	req       *http.Request
	retryable bool
	trailers  bool

	mu       sync.Mutex
	attempts int
	held     *http.Response
	done     bool
	// firstErr is the error the first attempt of a request declaring trailers returned.
	firstErr error
}

// run sends the request through p and returns the outcome.
func (c *retryCall) run(p resilience.Policy) (*http.Response, error) {
	ctx := resilience.WithRetryPredicate(c.req.Context(), c.retry)
	ctx = resilience.WithRetryDelay(ctx, c.delay)

	err := p.Do(ctx, c.attempt)

	c.mu.Lock()
	c.done = true
	resp, attempts := c.held, c.attempts
	c.held = nil
	c.mu.Unlock()

	setAttempts(AttributesFrom(c.req.Context()), attempts)

	if attempts == 0 {
		closeRequestBody(c.req)
	}

	var status attemptStatusError
	if err == nil || errors.As(err, &status) {
		return resp, nil
	}

	discard(resp)

	return nil, err
}

// attempt sends the next attempt. A response of a failed status is held and reported as an
// attemptStatusError; any other response is held as the result.
//
// The attempt is sent under a context derived from the request's, which hears the end of opCtx,
// the context the policy passes to the operation, only while the send is in flight: a policy
// composed with a timeout bounds the send, and the response body outlives the policy's Do, which
// ends opCtx as it returns. The derived context is released when the response body is closed, or
// at once on an error or a response without a body.
//
// A request declaring trailers is sent once whatever the policy decides: a retry policy composed
// inside p runs its own predicate rather than the call's, so every attempt after the first
// returns the first one's error without sending, and the first response stays held.
func (c *retryCall) attempt(opCtx context.Context) (err error) {
	c.mu.Lock()
	if c.done {
		c.mu.Unlock()

		return context.Canceled
	}

	if c.trailers {
		if c.attempts > 0 {
			first := c.firstErr
			c.mu.Unlock()

			return first
		}

		defer func() {
			c.mu.Lock()
			c.firstErr = err
			c.mu.Unlock()
		}()
	}

	c.attempts++
	n, prev := c.attempts, c.held
	c.held = nil
	c.mu.Unlock()

	discard(prev)

	actx, cancel := context.WithCancelCause(c.req.Context())
	stop := context.AfterFunc(opCtx, func() { cancel(context.Cause(opCtx)) })

	areq, err := attemptRequest(actx, c.req, n)
	if err != nil {
		stop()
		cancel(nil)

		return err
	}

	if c.trailers {
		// Clone copies Trailer, and the body sets the trailer values at its end on req's map, so
		// the attempt shares that map for them to be sent. Without GetBody nothing beneath the
		// Filter, such as net/http resending on a new HTTP/2 connection, opens the body again.
		areq.Trailer = c.req.Trailer
		areq.GetBody = nil
	}

	resp, err := c.next.RoundTrip(areq)

	stop()

	if err != nil {
		// The send ended because opCtx did: its cause, a timeout's refusal, is the attempt's error.
		if actx.Err() != nil && c.req.Context().Err() == nil {
			err = context.Cause(actx)
		}

		cancel(nil)

		return err
	}

	if resp == nil {
		cancel(nil)

		return errNilResponse()
	}

	if resp.Body == nil {
		cancel(nil)
	} else {
		resp.Body = onClose(resp.Body, func() { cancel(nil) })
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// The policy has returned without this attempt, so nothing will read or close its response.
	if c.done {
		discard(resp)

		return context.Canceled
	}

	c.held = resp
	if failedStatus(resp.StatusCode) {
		return attemptStatusError{code: resp.StatusCode}
	}

	return nil
}

// retry is the predicate of the call. It closes nothing: the policy may return as soon as it
// answers.
func (c *retryCall) retry(a resilience.Attempt) bool {
	if !c.retryable || c.req.Context().Err() != nil {
		return false
	}

	var (
		refusal   *resilience.RefusalError
		policyCfg *resilience.ConfigError
		clientCfg *ConfigError
		status    attemptStatusError
	)

	switch {
	case errors.As(a.Err, &refusal) && refusal.Reason != resilience.ReasonTimeout:
		return false
	case errors.As(a.Err, &policyCfg), errors.As(a.Err, &clientCfg):
		return false
	case errors.As(a.Err, &status):
		c.mu.Lock()
		resp := c.held
		c.mu.Unlock()

		if resp == nil || c.cfg.ceiling < 0 {
			return true
		}

		d, ok := retryAfter(resp.Header, c.cfg.clock.Now())

		return !ok || d <= c.cfg.ceiling
	default:
		return true
	}
}

// delay is the delay hook of the call. It runs only for an attempt that is retried, so it closes
// the held response, and returns that response's Retry-After when it has one.
func (c *retryCall) delay(resilience.Attempt) (time.Duration, bool) {
	c.mu.Lock()
	resp := c.held
	c.held = nil
	c.mu.Unlock()

	if resp == nil {
		return 0, false
	}

	defer discard(resp)

	return retryAfter(resp.Header, c.cfg.clock.Now())
}

// retryableRequest reports whether req may be sent again: its method is idempotent or the caller
// marked it so, and its body is absent or can be opened again.
func retryableRequest(req *http.Request) bool {
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	if !replayable {
		return false
	}

	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return true
	}

	return hasIdempotencyKey(req.Header) || idempotent(AttributesFrom(req.Context()))
}

// hasIdempotencyKey reports whether h carries a non-empty Idempotency-Key under any key that
// canonicalizes to it: a caller assigning to the map directly may use a key in another case.
func hasIdempotencyKey(h http.Header) bool {
	for key, values := range h {
		if len(values) > 0 && values[0] != "" && http.CanonicalHeaderKey(key) == "Idempotency-Key" {
			return true
		}
	}

	return false
}

// retryAfter returns the wait the Retry-After header of h asks for, measured from now, and false
// when h has none or it is neither a number of seconds nor an HTTP date. A date in the past is no
// wait; a number of seconds too large for a time.Duration, or for a uint64, is the longest one.
func retryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}

	secs, err := strconv.ParseUint(v, 10, 64)
	if err == nil {
		if secs > uint64(math.MaxInt64/int64(time.Second)) {
			return math.MaxInt64, true
		}

		return time.Duration(secs) * time.Second, true
	}

	// ParseUint reports ErrRange only for a run of digits, too many seconds for a uint64.
	if errors.Is(err, strconv.ErrRange) {
		return math.MaxInt64, true
	}

	at, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}

	return max(at.Sub(now), 0), true
}
