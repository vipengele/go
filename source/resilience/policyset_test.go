package resilience_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/resilience"
)

// startedBy returns the policies of the EventAttemptStarted events r holds, in order.
func startedBy(r *recorder) []string {
	var names []string
	for _, e := range r.all() {
		if e.Kind == resilience.EventAttemptStarted {
			names = append(names, e.Policy)
		}
	}
	return names
}

func newClock() *clocktest.Manual {
	return clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
}

func mustSet(t *testing.T, opts ...resilience.SetOption) *resilience.PolicySet {
	t.Helper()
	s, err := resilience.NewPolicySet(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func asConfigError(t *testing.T, err error) *resilience.ConfigError {
	t.Helper()
	var cfgErr *resilience.ConfigError
	if !errors.As(err, &cfgErr) {
		t.Fatalf("err = %v, want a *ConfigError", err)
	}
	return cfgErr
}

func TestGetLayersTheConfigurationEndToEnd(t *testing.T) {
	t.Parallel()

	s := mustSet(t,
		resilience.WithKindDefaults(func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 5 }),
		resilience.WithNameConfig("a", func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 3 }),
	)

	tests := []struct {
		name     string
		policy   string
		override []func(*resilience.BulkheadConfig)
		want     int
	}{
		{"kind default", "other", nil, 5},
		{"name configuration", "a", nil, 3},
		{"override", "b", []func(*resilience.BulkheadConfig){func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 2 }}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := resilience.Get(s, tt.policy, tt.override...)
			if err != nil {
				t.Fatal(err)
			}
			bh, ok := p.(*resilience.Bulkhead)
			if !ok {
				t.Fatalf("policy is %T, want *Bulkhead", p)
			}
			if got := bh.Available(); got != tt.want {
				t.Errorf("Available() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestGetRefusesAnOverrideForAnExistingPolicy(t *testing.T) {
	t.Parallel()

	s := mustSet(t)
	first, err := resilience.Get[resilience.RetryConfig](s, "x")
	if err != nil {
		t.Fatal(err)
	}

	_, err = resilience.Get(s, "x", func(c *resilience.RetryConfig) { c.MaxAttempts = 9 })
	cfgErr := asConfigError(t, err)
	if cfgErr.Option != "override" || cfgErr.Policy != "x/retry" {
		t.Errorf("err = %+v, want option override of x/retry", cfgErr)
	}

	again, err := resilience.Get[resilience.RetryConfig](s, "x")
	if err != nil || again != first {
		t.Errorf("Get without an override = %v, %v; want the existing policy", again, err)
	}

	other, err := resilience.Get(s, "y", func(c *resilience.RetryConfig) { c.MaxAttempts = 9 })
	if err != nil || other == first {
		t.Errorf("Get of another name = %v, %v; want a new policy", other, err)
	}
}

func TestGetNamesThePolicyAfterItsNameAndKind(t *testing.T) {
	t.Parallel()

	s := mustSet(t)
	want := map[string]resilience.Policy{}
	for _, kind := range []struct {
		name string
		get  func() (resilience.Policy, error)
	}{
		{"payments/retry", func() (resilience.Policy, error) { return resilience.Get[resilience.RetryConfig](s, "payments") }},
		{"payments/circuit-breaker", func() (resilience.Policy, error) { return resilience.Get[resilience.CircuitConfig](s, "payments") }},
		{"payments/rate-limiter", func() (resilience.Policy, error) { return resilience.Get[resilience.RateLimitConfig](s, "payments") }},
		{"payments/timeout", func() (resilience.Policy, error) { return resilience.Get[resilience.TimeoutConfig](s, "payments") }},
		{"payments/bulkhead", func() (resilience.Policy, error) { return resilience.Get[resilience.BulkheadConfig](s, "payments") }},
	} {
		p, err := kind.get()
		if err != nil {
			t.Fatal(err)
		}
		if p.Name() != kind.name {
			t.Errorf("Name() = %q, want %q", p.Name(), kind.name)
		}
		want[kind.name] = p
	}
	if len(want) != 5 {
		t.Errorf("names = %d, want 5 distinct", len(want))
	}
}

func TestGetRejectsAnEmptyNameAndAnInvalidOverride(t *testing.T) {
	t.Parallel()

	s := mustSet(t)
	if _, err := resilience.Get[resilience.RetryConfig](s, ""); err == nil {
		t.Error("Get with an empty name returned no error")
	} else {
		_ = asConfigError(t, err)
	}

	_, err := resilience.Get(s, "x", func(c *resilience.BulkheadConfig) { c.MaxQueue = 1 })
	cfgErr := asConfigError(t, err)
	if cfgErr.Policy != "x/bulkhead" || cfgErr.Option != "MaxWait" {
		t.Errorf("err = %+v, want MaxWait of x/bulkhead", cfgErr)
	}

	// The failed creation held nothing: a valid override still applies.
	if _, err := resilience.Get(s, "x", func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 1 }); err != nil {
		t.Errorf("Get after a failed creation: %v", err)
	}
}

func TestNewPolicySetValidatesEagerly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		opts       []resilience.SetOption
		wantPolicy string
		wantOption string
	}{
		{
			"kind layer",
			[]resilience.SetOption{resilience.WithKindDefaults(func(c *resilience.RetryConfig) { c.MaxAttempts = 0 })},
			"/retry", "MaxAttempts",
		},
		{
			"name layer",
			[]resilience.SetOption{resilience.WithNameConfig("a", func(c *resilience.RateLimitConfig) { c.Permits = 0 })},
			"a/rate-limiter", "Permits",
		},
		{
			"nil clock",
			[]resilience.SetOption{resilience.WithSetClock(nil)},
			"policy set", "WithSetClock",
		},
		{
			"nil listener",
			[]resilience.SetOption{resilience.WithSetListener(nil)},
			"policy set", "WithSetListener",
		},
		{
			"min calls above window calls",
			[]resilience.SetOption{resilience.WithNameConfig("a", func(c *resilience.CircuitConfig) { c.WindowCalls = 5 })},
			"a/circuit-breaker", "MinCalls",
		},
		{
			"empty name",
			[]resilience.SetOption{resilience.WithNameConfig("", func(*resilience.TimeoutConfig) {})},
			"policy set", "WithNameConfig",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, err := resilience.NewPolicySet(tt.opts...)
			if s != nil {
				t.Errorf("set = %v, want nil", s)
			}
			cfgErr := asConfigError(t, err)
			if cfgErr.Policy != tt.wantPolicy || cfgErr.Option != tt.wantOption {
				t.Errorf("err = %+v, want %s of %s", cfgErr, tt.wantOption, tt.wantPolicy)
			}
		})
	}
}

func TestPipelineMembersAreTheKindsConfiguredOrCreated(t *testing.T) {
	t.Parallel()

	s := mustSet(t,
		resilience.WithKindDefaults(func(c *resilience.TimeoutConfig) { c.Duration = time.Second }),
		resilience.WithNameConfig[resilience.BulkheadConfig]("a", nil),
		resilience.WithNameConfig("a", func(c *resilience.RetryConfig) { c.MaxAttempts = 2 }),
	)

	if got, want := s.Kinds("a"), []resilience.Kind{resilience.KindRetry, resilience.KindBulkhead}; !slices.Equal(got, want) {
		t.Errorf("Kinds(a) = %v, want %v", got, want)
	}
	if got := s.Kinds("b"); len(got) != 0 {
		t.Errorf("Kinds(b) = %v, want none: kind defaults alone do not count", got)
	}

	if _, err := resilience.Get[resilience.TimeoutConfig](s, "a"); err != nil {
		t.Fatal(err)
	}
	if got, want := s.Kinds("a"), []resilience.Kind{resilience.KindRetry, resilience.KindTimeout, resilience.KindBulkhead}; !slices.Equal(got, want) {
		t.Errorf("Kinds(a) after Get = %v, want %v", got, want)
	}

	p, err := s.Pipeline("a")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.Name(), "a/retry>a/timeout>a/bulkhead"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}

	if _, err := s.Pipeline("b"); err == nil {
		t.Error("Pipeline of a name with no kind returned no error")
	} else {
		_ = asConfigError(t, err)
	}
	if _, err := s.Pipeline(""); err == nil {
		t.Error("Pipeline of an empty name returned no error")
	}
}

func TestPipelineSharesItsMembersAndBuildsTheComposedValuePerCall(t *testing.T) {
	t.Parallel()

	s := mustSet(t,
		resilience.WithNameConfig("a", func(c *resilience.RetryConfig) { c.MaxAttempts = 2 }),
		resilience.WithNameConfig[resilience.BulkheadConfig]("a", nil),
	)

	first, err := s.Pipeline("a")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Pipeline("a")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Error("two Pipeline calls returned the same composed value, want one built per call")
	}
	r1, _ := resilience.Get[resilience.RetryConfig](s, "a")
	r2, _ := resilience.Get[resilience.RetryConfig](s, "a")
	if r1 != r2 {
		t.Error("the retry member is not shared")
	}
}

func TestTypeAssertionsOfTheStatefulPolicies(t *testing.T) {
	t.Parallel()

	s := mustSet(t)
	cb, _ := resilience.Get[resilience.CircuitConfig](s, "x")
	rl, _ := resilience.Get[resilience.RateLimitConfig](s, "x")
	bh, _ := resilience.Get[resilience.BulkheadConfig](s, "x")

	if _, ok := cb.(*resilience.CircuitBreaker); !ok {
		t.Errorf("circuit breaker is %T", cb)
	}
	if _, ok := rl.(*resilience.RateLimiter); !ok {
		t.Errorf("rate limiter is %T", rl)
	}
	if _, ok := bh.(*resilience.Bulkhead); !ok {
		t.Errorf("bulkhead is %T", bh)
	}
}

func TestSetForwardsTheEventsOfItsPolicies(t *testing.T) {
	t.Parallel()

	var r1, r2 recorder
	clk := newClock()
	s := mustSet(t,
		resilience.WithSetClock(clk),
		resilience.WithSetListener(r1.listen),
		resilience.WithSetListener(r2.listen),
	)

	p, err := resilience.Get[resilience.TimeoutConfig](s, "svc")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}

	for i, r := range []*recorder{&r1, &r2} {
		events := r.all()
		if len(events) != 2 || events[0].Kind != resilience.EventAttemptStarted || events[1].Kind != resilience.EventAttemptFinished {
			t.Fatalf("listener %d events = %v, want attempt started and finished", i, events)
		}
		if events[0].Policy != "svc/timeout" {
			t.Errorf("listener %d: Policy = %q, want svc/timeout", i, events[0].Policy)
		}
		if !events[0].Time.Equal(clk.Now()) {
			t.Errorf("listener %d: Time = %v, want the set's clock", i, events[0].Time)
		}
	}
}

func TestPipelineRunsTheKindsInTheFixedOrder(t *testing.T) {
	t.Parallel()

	var r recorder
	s := mustSet(t,
		resilience.WithSetClock(newClock()),
		resilience.WithSetListener(r.listen),
		// Configured in reverse of the pipeline order.
		resilience.WithNameConfig[resilience.BulkheadConfig]("svc", nil),
		resilience.WithNameConfig[resilience.TimeoutConfig]("svc", nil),
		resilience.WithNameConfig[resilience.RateLimitConfig]("svc", nil),
		resilience.WithNameConfig[resilience.CircuitConfig]("svc", nil),
		resilience.WithNameConfig[resilience.RetryConfig]("svc", nil),
	)

	p, err := s.Pipeline("svc")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// The rate limiter, the circuit breaker and the bulkhead emit no attempt events; retry and
	// timeout do, retry outermost.
	want := []string{"svc/retry", "svc/timeout"}
	if got := startedBy(&r); !slices.Equal(got, want) {
		t.Errorf("attempts started by %v, want %v", got, want)
	}
}

func TestPipelineTreatsRefusalsAndTimeoutsEachWay(t *testing.T) {
	t.Parallel()

	t.Run("a rate limit refusal is neither counted nor retried", func(t *testing.T) {
		t.Parallel()

		var r recorder
		s := mustSet(t,
			resilience.WithSetClock(newClock()),
			resilience.WithSetListener(r.listen),
			resilience.WithNameConfig("svc", func(c *resilience.RateLimitConfig) { c.Permits = 1; c.Period = time.Hour }),
			resilience.WithNameConfig[resilience.CircuitConfig]("svc", nil),
			resilience.WithNameConfig[resilience.RetryConfig]("svc", nil),
		)
		p, err := s.Pipeline("svc")
		if err != nil {
			t.Fatal(err)
		}
		op := func(context.Context) error { return nil }

		if err := p.Do(context.Background(), op); err != nil {
			t.Fatal(err)
		}
		err = p.Do(context.Background(), op)
		var refusal *resilience.RefusalError
		if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonRateLimit || refusal.Policy != "svc/rate-limiter" {
			t.Fatalf("err = %v, want a rate limit refusal of svc/rate-limiter", err)
		}

		if got, want := startedBy(&r), []string{"svc/retry", "svc/retry"}; !slices.Equal(got, want) {
			t.Errorf("retry attempts = %v, want one per call: the refusal was retried", got)
		}
		cb, _ := resilience.Get[resilience.CircuitConfig](s, "svc")
		snap := cb.(*resilience.CircuitBreaker).Snapshot()
		if snap.Calls != 1 || snap.Failures != 0 {
			t.Errorf("breaker counts %d calls and %d failures, want 1 and 0", snap.Calls, snap.Failures)
		}
	})

	t.Run("a bulkhead refusal is neither counted nor retried", func(t *testing.T) {
		t.Parallel()

		var r recorder
		s := mustSet(t,
			resilience.WithSetClock(newClock()),
			resilience.WithSetListener(r.listen),
			resilience.WithNameConfig("svc", func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 1 }),
			resilience.WithNameConfig[resilience.CircuitConfig]("svc", nil),
			resilience.WithNameConfig[resilience.RetryConfig]("svc", nil),
		)
		p, err := s.Pipeline("svc")
		if err != nil {
			t.Fatal(err)
		}

		held := make(chan struct{})
		release := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- p.Do(context.Background(), func(context.Context) error {
				close(held)
				<-release
				return nil
			})
		}()
		<-held

		err = p.Do(context.Background(), func(context.Context) error { return nil })
		var refusal *resilience.RefusalError
		if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonBulkheadFull {
			t.Fatalf("err = %v, want a bulkhead full refusal", err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}

		if got := len(startedBy(&r)); got != 2 {
			t.Errorf("retry attempts = %d, want 2: the refusal was retried", got)
		}
		cb, _ := resilience.Get[resilience.CircuitConfig](s, "svc")
		if snap := cb.(*resilience.CircuitBreaker).Snapshot(); snap.Calls != 1 || snap.Failures != 0 {
			t.Errorf("breaker counts %d calls and %d failures, want 1 and 0", snap.Calls, snap.Failures)
		}
	})

	t.Run("a timeout is counted and retried", func(t *testing.T) {
		t.Parallel()

		clk := newClock()
		s := mustSet(t,
			resilience.WithSetClock(clk),
			resilience.WithNameConfig("svc", func(c *resilience.TimeoutConfig) { c.Duration = time.Second }),
			resilience.WithNameConfig("svc", func(c *resilience.RetryConfig) {
				c.MaxAttempts = 2
				c.Backoff = zeroBackoff{}
			}),
			resilience.WithNameConfig[resilience.CircuitConfig]("svc", nil),
		)
		p, err := s.Pipeline("svc")
		if err != nil {
			t.Fatal(err)
		}

		var calls int
		done := make(chan error, 1)
		go func() {
			done <- p.Do(context.Background(), func(ctx context.Context) error {
				calls++
				<-ctx.Done()
				return ctx.Err()
			})
		}()
		for range 2 {
			waitPending(t, clk, 1)
			clk.Advance(time.Second)
		}

		err = <-done
		var refusal *resilience.RefusalError
		if !errors.As(err, &refusal) || refusal.Reason != resilience.ReasonTimeout || refusal.Policy != "svc/timeout" {
			t.Fatalf("err = %v, want a timeout refusal of svc/timeout", err)
		}
		if calls != 2 {
			t.Errorf("calls = %d, want 2: the timeout was not retried", calls)
		}
		cb, _ := resilience.Get[resilience.CircuitConfig](s, "svc")
		if snap := cb.(*resilience.CircuitBreaker).Snapshot(); snap.Failures != 2 {
			t.Errorf("breaker failures = %d, want 2", snap.Failures)
		}
	})
}

// zeroBackoff waits nothing between attempts.
type zeroBackoff struct{}

func (zeroBackoff) Delay(int) time.Duration { return 0 }

func TestGetIsSafeForConcurrentUse(t *testing.T) {
	t.Parallel()

	s := mustSet(t)
	const workers = 32
	got := make([]resilience.Policy, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := resilience.Get[resilience.BulkheadConfig](s, "shared")
			if err != nil {
				t.Error(err)
			}
			got[i] = p
			_ = s.Kinds("shared")
		}()
	}
	wg.Wait()

	for i, p := range got {
		if p != got[0] {
			t.Fatalf("worker %d got a different policy", i)
		}
	}
}
