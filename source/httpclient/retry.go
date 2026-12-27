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
	clock    clock.Clock
	ceiling  time.Duration
	classify func(RetryOutcome) (RetryDecision, bool)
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
// longer wait is not retried and is returned as it is. The ceiling holds for a RetryAfter decision
// of a classifier too (WithRetryClassifier). A d of 0 selects the default, 30 seconds,
// and a negative d sets no ceiling.
func WithRetryAfterCeiling(d time.Duration) RetryOption {
	return func(cfg *retryConfig) {
		if d == 0 {
			d = defaultRetryAfterCeiling
		}

		cfg.ceiling = d
	}
}

// A RetryOutcome is what one attempt of a request ended with, as a retry Filter shows it to the
// classifier of WithRetryClassifier. It is valid until the classifier returns.
type RetryOutcome struct {
	// Request is the request the Filter received. The classifier must not modify it or read its
	// body.
	Request *http.Request

	// Response is the response of the attempt, nil when Err is set. The classifier reads its body
	// through Body alone, and must not close it. The body of a 101 Switching Protocols response is
	// the upgraded connection, which the classifier leaves unread and decides on by the status and
	// the headers.
	Response *http.Response

	// Err is the error of the attempt, nil when Response is set.
	Err error

	// Attempt is the number of the attempt, counted from 1.
	Attempt int
}

// Body returns the first limit bytes of the response body, or all of it when it is shorter. It
// reads them when called and joins them back in front of the rest, so whoever reads the body
// afterwards gets it whole, and a further call starts again at the first byte. When reading fails
// it returns the bytes read before the error and an error that quotes nothing the server sent; the
// body yields the original error after those bytes. It returns nothing when there is no response,
// the response has no body, or limit is 0 or less, and nothing for a 101 Switching Protocols
// response, whose upgraded connection it leaves unread: no context interrupts a read of one, so a
// silent peer would block it for good.
func (o RetryOutcome) Body(limit int64) ([]byte, error) {
	if o.Response == nil || o.Response.Body == nil || o.Response.StatusCode == http.StatusSwitchingProtocols {
		return nil, nil
	}

	head, body, err := peekBody(o.Response.Body, limit)
	o.Response.Body = body

	return head, redactBodyError(err)
}

// A RetryDecision says whether an attempt is followed by another, and after which wait. RetryAfter,
// RetryWithBackoff and DoNotRetry return one; the zero RetryDecision is DoNotRetry's.
type RetryDecision struct {
	retry   bool
	backoff bool
	wait    time.Duration
}

// RetryAfter returns the decision to send the request again after d. A d of 0 or less sends it at
// once.
func RetryAfter(d time.Duration) RetryDecision {
	return RetryDecision{retry: true, wait: max(d, 0)}
}

// RetryWithBackoff returns the decision to send the request again after the policy's own delay.
func RetryWithBackoff() RetryDecision {
	return RetryDecision{retry: true, backoff: true}
}

// DoNotRetry returns the decision to send the request no more, whatever the attempt ended with.
func DoNotRetry() RetryDecision {
	return RetryDecision{}
}

// WithRetryClassifier sets the function that decides whether an attempt is followed by another. The
// Filter asks classify about every response, one of status 200 included, and about every error of
// the Transport it wraps. A decision returned with true replaces the Filter's rules on the status,
// on the method and on Retry-After for that attempt; false keeps them. The last
// WithRetryClassifier given is the one that applies, and a nil classify selects the Filter's own
// rules. Requests sent at once call classify concurrently.
//
// A decision to retry also overrides the rule that only an idempotent request is sent again: it is
// the caller's statement that the server did nothing with the request, so a POST the server may
// have carried out must not get one.
//
// A decision cannot cause a retry after a *resilience.RefusalError other than a timeout, a
// *resilience.ConfigError, a *ConfigError, a *RedirectHostError, a *RedirectSchemeError, a
// *RedirectBodyError or a *RedirectLimitError, once the request's context has ended, for a request
// whose body cannot be opened again or that declares trailers, or beyond the policy's attempts.
//
// The Filter does not wait for a RetryAfter longer than the ceiling (WithRetryAfterCeiling), or
// longer than the time left, on the system clock whatever the Filter's clock, until the deadline of
// the request's context: it returns the response or the error it has at once. The delay of a
// RetryWithBackoff is not compared with either.
//
// A policy retries only a failed attempt, so an answer decided to be retried is a failure to the
// policy whatever its status, and counts as one for a circuit breaker composed into it. DoNotRetry
// does not make a failed status a success: a 503 still counts as a failure. When the attempts run
// out on such an answer, the Filter returns the response with a nil error.
//
// classify runs within the attempt, so a timeout composed into the policy bounds what it reads with
// RetryOutcome.Body. When the attempt's context ends before classify returns, the decision is
// dropped and the response discarded, and the attempt fails with the error of the request's context
// when that has ended, and with the cause of the attempt's context otherwise. The decision is also
// dropped when the policy puts its own error in place of the attempt's.
func WithRetryClassifier(classify func(RetryOutcome) (RetryDecision, bool)) RetryOption {
	return func(cfg *retryConfig) {
		cfg.classify = classify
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
//   - the error is not a redirect a RedirectPolicy refuses: a *RedirectHostError,
//     *RedirectSchemeError, *RedirectBodyError or *RedirectLimitError;
//   - the request's context has not ended;
//   - the response asks, with Retry-After, for no wait longer than the ceiling
//     (WithRetryAfterCeiling).
//
// WithRetryClassifier lets the caller decide for an attempt in place of the rules on the status, the
// method and Retry-After.
//
// The wait before a retry is the failed response's Retry-After, in seconds or as an HTTP date on
// the Filter's clock (WithRetryClock), a date in the past counting as no wait; without one it is
// p's backoff. Retry-After and its ceiling apply to an attempt that failed with the response's
// status; an attempt whose error the policy replaced, such as with a composed timeout's refusal,
// waits p's backoff. The rules above bind a retry policy composed inside p too, but it waits its own
// backoff, not Retry-After or a classifier's wait.
//
// Each attempt is a clone of the request whose context records its number (Attempt), with a body
// from GetBody after the first. The send of an attempt is bounded by the context p passes to its
// operation as well as by the request's, so a timeout composed into p bounds each attempt it wraps,
// and an attempt it cuts short fails with its refusal; the response body, once returned, is bounded
// by the request's context alone.
//
// When the attempts run out, or a failed response is not retried, the Filter returns that response
// with a nil error, so the terminals report its status. Otherwise it returns the response of the
// attempt that succeeded, or the error and a nil response; it closes the body of every other
// response it received without reading the rest. It records the number of attempts it made under
// Attempts in the request's Attributes.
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

// attemptStatusError is the error of an attempt that received a response of a failed status, or one
// the classifier decided to retry. It stays inside the Filter: the response itself is what the
// Filter returns.
type attemptStatusError struct {
	code int
}

func (e attemptStatusError) Error() string {
	return fmt.Sprintf("httpclient: attempt received status %d", e.code)
}

// classifiedError is the error of an attempt the classifier decided on. It carries the decision, so
// the decision holds for that attempt alone and is lost with an error the policy puts in its
// place. It stays inside the Filter, which returns err or the response.
type classifiedError struct {
	decision RetryDecision
	err      error
}

func (e *classifiedError) Error() string { return e.err.Error() }

func (e *classifiedError) Unwrap() error { return e.err }

// attemptEnd is the cause an attempt's context ends with when the policy ended the attempt while the
// request's own context was live. It tells the Filters beneath that end from a caller's cancellation,
// and stays beneath the Filter, which returns cause.
type attemptEnd struct {
	cause error
}

func (e *attemptEnd) Error() string { return e.cause.Error() }

func (e *attemptEnd) Unwrap() error { return e.cause }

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
	// lastErr is the error the latest attempt returned, nil once retry has approved another.
	lastErr error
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

	if classified, ok := err.(*classifiedError); ok {
		err = classified.err
	}

	return nil, err
}

// attempt sends the next attempt. A response of a failed status, or one the classifier decided to
// retry, is held and reported as an attemptStatusError; any other response is held as the result.
//
// The attempt is sent under a context derived from the request's, which hears the end of opCtx,
// the context the policy passes to the operation, only while the send is in flight and the
// classifier decides on its response: a policy composed with a timeout bounds both, and the
// response body outlives the policy's Do, which ends opCtx as it returns. The derived context is
// released when the response body is closed, or at once on an error or a response without a body.
//
// A retry policy composed inside p runs its own predicate rather than the call's, so an attempt
// that follows an error retry has not approved asks retry itself: when it refuses, the attempt
// returns that error without sending, and the response stays held. A request declaring trailers is
// sent once whatever the policy decides, after a success too.
func (c *retryCall) attempt(opCtx context.Context) (err error) {
	c.mu.Lock()
	last := c.lastErr
	c.mu.Unlock()

	// retry takes the mutex itself.
	if last != nil && !c.retry(resilience.Attempt{Err: last}) {
		return last
	}

	c.mu.Lock()
	if c.done {
		c.mu.Unlock()

		return context.Canceled
	}

	// Checked under the lock that counts the attempt, so of concurrent attempts one is sent.
	if c.trailers && c.attempts > 0 {
		defer c.mu.Unlock()

		return c.lastErr
	}

	defer func() {
		c.mu.Lock()
		c.lastErr = err
		c.mu.Unlock()
	}()

	c.attempts++
	n, prev := c.attempts, c.held
	c.held = nil
	c.mu.Unlock()

	discard(prev)

	actx, cancel := context.WithCancelCause(c.req.Context())
	stop := context.AfterFunc(opCtx, func() {
		cause := context.Cause(opCtx)

		// The end of the request's context can reach opCtx before actx.
		if c.req.Context().Err() == nil {
			cause = &attemptEnd{cause: cause}
		}

		cancel(cause)
	})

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

	if err != nil || resp == nil || c.cfg.classify == nil {
		stop()
	}

	if err != nil {
		cause := context.Cause(actx)
		cancel(nil)

		// The send ended because opCtx did: its cause, a timeout's refusal, is the attempt's error,
		// which is the policy's and not the classifier's to decide on. That holds when the request's
		// context has ended since, as err can carry the attemptEnd.
		if end, ok := cause.(*attemptEnd); ok {
			return end.cause
		}

		return c.classified(nil, withContextError(c.req.Context(), err), n)
	}

	if resp == nil {
		cancel(nil)

		return c.classified(nil, errNilResponse(), n)
	}

	if resp.Body == nil {
		cancel(nil)
	} else {
		resp.Body = onClose(resp.Body, func() { cancel(nil) })
	}

	var failure error
	if failedStatus(resp.StatusCode) {
		failure = attemptStatusError{code: resp.StatusCode}
	}

	if c.cfg.classify != nil {
		failure = c.classified(resp, failure, n)

		// opCtx or the request's context, which reaches opCtx in no set order, ended before the
		// classifier returned, which cut off the response body. An ended request context is
		// reported as its own error, which a composed policy tells apart from a failure; otherwise
		// the cause, a timeout's refusal, is the attempt's error.
		if !stop() || c.req.Context().Err() != nil {
			discard(resp)

			if err := c.req.Context().Err(); err != nil {
				return err
			}

			return context.Cause(opCtx)
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// The policy has returned without this attempt, so nothing will read or close its response.
	if c.done {
		discard(resp)

		return context.Canceled
	}

	c.held = resp

	return failure
}

// classified returns the error of attempt n, which ended with resp or with err: err is the error of
// the send, the attemptStatusError of a failed status, or nil. The result is a *classifiedError when
// the classifier decided on the attempt, and err when it did not or when it wants no retry of a
// success. It is called without the mutex, since the classifier is the caller's code and may block.
func (c *retryCall) classified(resp *http.Response, err error, n int) error {
	if c.cfg.classify == nil {
		return err
	}

	outcome := RetryOutcome{Request: c.req, Response: resp, Attempt: n}
	if resp == nil {
		outcome.Err = err
	}

	decision, ok := c.cfg.classify(outcome)
	if !ok || err == nil && !decision.retry {
		return err
	}

	if err == nil {
		err = attemptStatusError{code: resp.StatusCode}
	}

	return &classifiedError{decision: decision, err: err}
}

// retry is the predicate of the call. It closes nothing: the policy may return as soon as it
// answers. Approving another attempt clears lastErr, so a decision the attempt's error carries is
// dropped when the policy put its own error in place of it.
func (c *retryCall) retry(a resilience.Attempt) (again bool) {
	defer func() {
		if again {
			c.mu.Lock()
			c.lastErr = nil
			c.mu.Unlock()
		}
	}()

	var (
		classified *classifiedError
		refusal    *resilience.RefusalError
		policyCfg  *resilience.ConfigError
		clientCfg  *ConfigError
		status     attemptStatusError
		host       *RedirectHostError
		scheme     *RedirectSchemeError
		body       *RedirectBodyError
		limit      *RedirectLimitError
	)

	retryable := c.retryable
	if errors.As(a.Err, &classified) {
		retryable = !c.trailers && replayable(c.req)
	}

	if !retryable || c.req.Context().Err() != nil {
		return false
	}

	switch {
	case errors.As(a.Err, &refusal) && refusal.Reason != resilience.ReasonTimeout:
		return false
	case errors.As(a.Err, &policyCfg), errors.As(a.Err, &clientCfg):
		return false
	case errors.As(a.Err, &host), errors.As(a.Err, &scheme), errors.As(a.Err, &body), errors.As(a.Err, &limit):
		return false
	case classified != nil:
		return c.follows(classified.decision)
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

// follows reports whether the Filter carries out d: it is a retry, and a wait it names is within the
// ceiling and the time left to the deadline of the request's context, which is a time of the system
// clock.
func (c *retryCall) follows(d RetryDecision) bool {
	if !d.retry || d.backoff {
		return d.retry
	}

	if c.cfg.ceiling >= 0 && d.wait > c.cfg.ceiling {
		return false
	}

	deadline, ok := c.req.Context().Deadline()

	return !ok || d.wait <= time.Until(deadline)
}

// delay is the delay hook of the call. It runs only for an attempt that is retried, so it closes
// the held response, and returns the wait the classifier decided on or else that response's
// Retry-After when it has one and the attempt failed with its status. retry holds the ceiling for
// that error alone, so a Retry-After taken for any other is waited uncapped.
func (c *retryCall) delay(a resilience.Attempt) (time.Duration, bool) {
	c.mu.Lock()
	resp := c.held
	c.held = nil
	c.mu.Unlock()

	defer discard(resp)

	var classified *classifiedError
	if errors.As(a.Err, &classified) {
		return classified.decision.wait, !classified.decision.backoff
	}

	var status attemptStatusError
	if resp == nil || !errors.As(a.Err, &status) {
		return 0, false
	}

	return retryAfter(resp.Header, c.cfg.clock.Now())
}

// retryableRequest reports whether req may be sent again: its method is idempotent or the caller
// marked it so, and its body is absent or can be opened again.
func retryableRequest(req *http.Request) bool {
	if !replayable(req) {
		return false
	}

	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return true
	}

	return hasIdempotencyKey(req.Header) || idempotent(AttributesFrom(req.Context()))
}

// replayable reports whether the body of req is absent or can be opened again.
func replayable(req *http.Request) bool {
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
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
