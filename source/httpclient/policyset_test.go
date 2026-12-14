package httpclient

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

// newSet returns a policy set on a manual clock, configured by opts.
func newSet(t *testing.T, opts ...resilience.SetOption) *resilience.PolicySet {
	t.Helper()

	set, err := resilience.NewPolicySet(append([]resilience.SetOption{
		resilience.WithSetClock(clocktest.New(retryStart())),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return set
}

// allKinds returns options configuring every kind under name with its defaults.
func allKinds(name string) []resilience.SetOption {
	return []resilience.SetOption{
		resilience.WithNameConfig[resilience.RetryConfig](name, nil),
		resilience.WithNameConfig[resilience.CircuitConfig](name, nil),
		resilience.WithNameConfig[resilience.RateLimitConfig](name, nil),
		resilience.WithNameConfig[resilience.TimeoutConfig](name, nil),
		resilience.WithNameConfig[resilience.BulkheadConfig](name, nil),
	}
}

// byHost names a request by its URL's host.
func byHost(req *http.Request) string {
	return req.URL.Host
}

// placement is a Filter's name and order.
type placement struct {
	name  string
	order int
}

// placed returns the placement of each Filter of c's chain, in the sequence they were added.
func placed(c *Client) []placement {
	out := make([]placement, len(c.cfg.chain.filters))
	for i, f := range c.cfg.chain.filters {
		out[i] = placement{name: f.Name(), order: f.Order()}
	}

	return out
}

func TestWithPolicySetAddsAFilterPerKindOnItsBand(t *testing.T) {
	t.Parallel()

	c, err := New(WithPolicySet(newSet(t, allKinds("api")...), "api"))
	if err != nil {
		t.Fatal(err)
	}

	want := []placement{
		{"api/retry", OrderRetry},
		{"api/circuit-breaker", OrderCircuitBreaker},
		{"api/rate-limiter", OrderRateLimiter},
		{"api/timeout", OrderTimeout},
		{"api/bulkhead", OrderBulkhead},
	}
	if got := placed(c); !slices.Equal(got, want) {
		t.Errorf("filters = %v; want %v", got, want)
	}
}

func TestWithPolicySetAddsOnlyTheConfiguredKinds(t *testing.T) {
	t.Parallel()

	set := newSet(t, resilience.WithNameConfig[resilience.RetryConfig]("api", nil))

	c, err := New(WithPolicySet(set, "api"))
	if err != nil {
		t.Fatal(err)
	}

	if got, want := placed(c), []placement{{"api/retry", OrderRetry}}; !slices.Equal(got, want) {
		t.Errorf("filters = %v; want %v", got, want)
	}
}

func TestWithPolicySetSendsThroughThePolicies(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t, httpclienttest.Respond(http.StatusOK, "ok"))

	c, err := New(WithEngine(engine), WithPolicySet(newSet(t, allKinds("api")...), "api"))
	if err != nil {
		t.Fatal(err)
	}

	got, err := c.Get("http://example.test/").Text(t.Context())
	if err != nil || got != "ok" {
		t.Errorf("Text = %q, %v; want %q", got, err, "ok")
	}
}

func TestWithPolicySetAgainWithTheSameNameReplacesItsFilters(t *testing.T) {
	t.Parallel()

	set := newSet(t, allKinds("api")...)

	c, err := New(WithPolicySet(set, "api"), WithPolicySet(set, "api"))
	if err != nil {
		t.Fatalf("New = %v; want no error", err)
	}

	if n := len(c.cfg.chain.filters); n != 5 {
		t.Errorf("%d filters; want 5", n)
	}
}

func TestWithPolicySetRefusesWhatItCannotAdd(t *testing.T) {
	t.Parallel()

	// failing configures a retry policy under "api" that is valid when the set validates it and
	// invalid when Get creates it.
	calls := 0
	failing := newSet(t, resilience.WithNameConfig("api", func(c *resilience.RetryConfig) {
		calls++
		if calls > 1 {
			c.MaxAttempts = 0
		}
	}))

	for name, tc := range map[string]struct {
		opt    Option
		field  string
		reason string
	}{
		"no kind":    {WithPolicySet(newSet(t, allKinds("other")...), "api"), "PolicySet.Name", "no kind"},
		"empty name": {WithPolicySet(newSet(t, allKinds("api")...), ""), "PolicySet.Name", "is empty"},
		"nil set":    {WithPolicySet(nil, "api"), "PolicySet", "is nil"},
		"failed Get": {WithPolicySet(failing, "api"), "PolicySet", "MaxAttempts"},
	} {
		var cfgErr *ConfigError
		if c, err := New(tc.opt); !errors.As(err, &cfgErr) || c != nil {
			t.Errorf("%s: New = %v, %v; want a *ConfigError", name, c, err)

			continue
		}

		if cfgErr.Field != tc.field || !strings.Contains(cfgErr.Reason, tc.reason) {
			t.Errorf("%s: %v; want field %s, a reason holding %q", name, cfgErr, tc.field, tc.reason)
		}
	}
}

func TestWithPolicySetByRefusesWhatItCannotAdd(t *testing.T) {
	t.Parallel()

	set := newSet(t)

	for name, opt := range map[string]Option{
		"nil set":      WithPolicySetBy(nil, byHost, resilience.KindRetry),
		"nil namer":    WithPolicySetBy(set, nil, resilience.KindRetry),
		"no kinds":     WithPolicySetBy(set, byHost),
		"unknown kind": WithPolicySetBy(set, byHost, resilience.KindRetry, "fallback"),
	} {
		var cfgErr *ConfigError
		if c, err := New(opt); !errors.As(err, &cfgErr) || c != nil {
			t.Errorf("%s: New = %v, %v; want a *ConfigError", name, c, err)
		}
	}
}

func TestWithPolicySetByAddsAFilterPerKindNamedAfterIt(t *testing.T) {
	t.Parallel()

	c, err := New(WithPolicySetBy(newSet(t), byHost,
		resilience.KindBulkhead, resilience.KindRetry, resilience.KindRetry))
	if err != nil {
		t.Fatal(err)
	}

	want := []placement{{"bulkhead", OrderBulkhead}, {"retry", OrderRetry}}
	if got := placed(c); !slices.Equal(got, want) {
		t.Errorf("filters = %v; want %v", got, want)
	}
}

func TestPolicyFiltersSharingABandAreRefused(t *testing.T) {
	t.Parallel()

	set := newSet(t, append(allKinds("a"), allKinds("b")...)...)
	mine := NewFilter("mine", OrderRetry, func(next Transport) Transport { return next })

	for name, opts := range map[string][]Option{
		"two names":      {WithPolicySet(set, "a"), WithPolicySet(set, "b")},
		"set and namer":  {WithPolicySet(set, "a"), WithPolicySetBy(set, byHost, resilience.KindRetry)},
		"set and filter": {WithPolicySet(set, "a"), WithFilter(mine)},
	} {
		var dupErr *DuplicateOrderError
		if c, err := New(opts...); !errors.As(err, &dupErr) || c != nil {
			t.Errorf("%s: New = %v, %v; want a *DuplicateOrderError", name, c, err)
		}
	}
}

func TestWithPolicySetByOpensABreakerPerName(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusOK, "b"))

	c, err := New(WithEngine(engine), WithPolicySetBy(breakerSet(t), byHost, resilience.KindCircuitBreaker))
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		var statusErr *StatusError
		if err := c.Get("http://a.test/").Do(t.Context()); !errors.As(err, &statusErr) {
			t.Fatalf("Do = %v; want a *StatusError", err)
		}
	}

	var refusal *resilience.RefusalError
	if err := c.Get("http://a.test/").Do(t.Context()); !errors.As(err, &refusal) ||
		refusal.Reason != resilience.ReasonCircuitOpen {
		t.Errorf("Do = %v; want a circuit-open refusal", err)
	}

	if got, err := c.Get("http://b.test/").Text(t.Context()); err != nil || got != "b" {
		t.Errorf("Text = %q, %v; want %q", got, err, "b")
	}

	if n := engine.Calls(); n != 3 {
		t.Errorf("%d calls; want 3", n)
	}
}

func TestWithPolicySetByFailsARequestWithAnEmptyName(t *testing.T) {
	t.Parallel()

	engine := httpclienttest.New(t)

	c, err := New(WithEngine(engine), WithPolicySetBy(newSet(t),
		func(*http.Request) string { return "" }, resilience.KindCircuitBreaker))
	if err != nil {
		t.Fatal(err)
	}

	var cfgErr *resilience.ConfigError
	if err := c.Get("http://a.test/").Do(t.Context()); !errors.As(err, &cfgErr) {
		t.Errorf("Do = %v; want a *resilience.ConfigError", err)
	}

	if n := engine.Calls(); n != 0 {
		t.Errorf("%d calls; want 0", n)
	}
}

func TestWithRetargetsThroughWithPolicySetBy(t *testing.T) {
	t.Parallel()

	first, second := breakerSet(t), breakerSet(t)
	engine := httpclienttest.New(t,
		httpclienttest.Respond(http.StatusServiceUnavailable, ""),
		httpclienttest.Respond(http.StatusServiceUnavailable, ""))

	c, err := New(WithEngine(engine), WithPolicySetBy(first, byHost, resilience.KindCircuitBreaker))
	if err != nil {
		t.Fatal(err)
	}

	moved, err := c.With(WithPolicySetBy(second, byHost, resilience.KindCircuitBreaker))
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		_ = moved.Get("http://a.test/").Do(t.Context())
	}

	if kinds := first.Kinds("a.test"); len(kinds) != 0 {
		t.Errorf("first set holds %v under a.test; want nothing", kinds)
	}

	p, err := resilience.Get[resilience.CircuitConfig](second, "a.test")
	if err != nil {
		t.Fatal(err)
	}

	if s := p.(*resilience.CircuitBreaker).State(); s != resilience.StateOpen {
		t.Errorf("State = %s; want open", s)
	}

	if n := len(moved.cfg.chain.filters); n != 1 {
		t.Errorf("%d filters; want 1", n)
	}
}

func TestWithPolicySetByAddsAFilterForEveryKind(t *testing.T) {
	t.Parallel()

	c, err := New(WithPolicySetBy(newSet(t), byHost,
		resilience.KindRetry, resilience.KindCircuitBreaker, resilience.KindRateLimiter,
		resilience.KindTimeout, resilience.KindBulkhead))
	if err != nil {
		t.Fatal(err)
	}

	want := []placement{
		{"retry", OrderRetry}, {"circuit-breaker", OrderCircuitBreaker}, {"rate-limiter", OrderRateLimiter},
		{"timeout", OrderTimeout}, {"bulkhead", OrderBulkhead},
	}
	if got := placed(c); !slices.Equal(got, want) {
		t.Errorf("filters = %v; want %v", got, want)
	}
}
