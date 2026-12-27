package resilience_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/resilience"
)

// circuitFixture is a breaker on a manual clock with a recorder of its events.
type circuitFixture struct {
	t      *testing.T
	clock  *clocktest.Manual
	events *recorder
	cb     *resilience.CircuitBreaker
}

// newCircuit returns a fixture whose breaker has a count window of 4 calls, opens at a failure
// rate of 0.5 from 2 calls, stays open for a minute and admits 2 trial calls.
func newCircuit(t *testing.T, mutate ...func(*resilience.CircuitConfig)) *circuitFixture {
	t.Helper()

	cfg := resilience.CircuitConfig{
		FailureRate:   0.5,
		WindowCalls:   4,
		MinCalls:      2,
		OpenFor:       time.Minute,
		HalfOpenCalls: 2,
	}
	for _, m := range mutate {
		m(&cfg)
	}

	f := &circuitFixture{t: t, clock: newManual(), events: &recorder{}}
	cb, err := resilience.NewCircuitBreaker("breaker", cfg,
		resilience.WithClock(f.clock), resilience.WithListener(f.events.listen))
	if err != nil {
		t.Fatalf("NewCircuitBreaker: %v", err)
	}
	f.cb = cb
	return f
}

func (f *circuitFixture) succeed() error {
	f.t.Helper()
	return f.cb.Do(context.Background(), func(context.Context) error { return nil })
}

func (f *circuitFixture) fail() error {
	f.t.Helper()
	return f.cb.Do(context.Background(), func(context.Context) error { return errBoom })
}

func (f *circuitFixture) wantState(want resilience.State) {
	f.t.Helper()
	if got := f.cb.State(); got != want {
		f.t.Fatalf("State() = %q, want %q", got, want)
	}
}

// open drives the breaker from closed to open with two failures.
func (f *circuitFixture) open() {
	f.t.Helper()
	_ = f.fail()
	_ = f.fail()
	f.wantState(resilience.StateOpen)
}

func wantRefusal(t *testing.T, err error) *resilience.RefusalError {
	t.Helper()

	var re *resilience.RefusalError
	if !errors.As(err, &re) || re.Reason != resilience.ReasonCircuitOpen || re.Policy != "breaker" {
		t.Fatalf("err = %v, want a circuit open refusal of breaker", err)
	}
	return re
}

func TestCircuitBreakerRejectsABadConfig(t *testing.T) {
	t.Parallel()

	good := resilience.CircuitConfig{
		FailureRate: 0.5, WindowCalls: 4, MinCalls: 1, OpenFor: time.Second, HalfOpenCalls: 1,
	}
	tests := []struct {
		name   string
		cname  string
		mutate func(*resilience.CircuitConfig)
		option string
	}{
		{"empty name", "", func(*resilience.CircuitConfig) {}, "name"},
		{"zero failure rate", "b", func(c *resilience.CircuitConfig) { c.FailureRate = 0 }, "FailureRate"},
		{"failure rate above 1", "b", func(c *resilience.CircuitConfig) { c.FailureRate = 1.1 }, "FailureRate"},
		{"negative window time", "b", func(c *resilience.CircuitConfig) { c.WindowTime = -1 }, "WindowTime"},
		{"no window", "b", func(c *resilience.CircuitConfig) { c.WindowCalls = 0 }, "WindowCalls"},
		{"no min calls", "b", func(c *resilience.CircuitConfig) { c.MinCalls = 0 }, "MinCalls"},
		{"min calls above window calls", "b", func(c *resilience.CircuitConfig) { c.MinCalls = 5 }, "MinCalls"},
		{"no open for", "b", func(c *resilience.CircuitConfig) { c.OpenFor = 0 }, "OpenFor"},
		{"no half-open calls", "b", func(c *resilience.CircuitConfig) { c.HalfOpenCalls = 0 }, "HalfOpenCalls"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := good
			tt.mutate(&cfg)
			cb, err := resilience.NewCircuitBreaker(tt.cname, cfg)
			var ce *resilience.ConfigError
			if !errors.As(err, &ce) || ce.Option != tt.option {
				t.Fatalf("err = %v, want a *ConfigError for %s", err, tt.option)
			}
			if cb != nil {
				t.Error("breaker is not nil alongside an error")
			}
		})
	}

	t.Run("bad options", func(t *testing.T) {
		t.Parallel()

		_, err := resilience.NewCircuitBreaker("b", good, resilience.WithClock(nil))
		var ce *resilience.ConfigError
		if !errors.As(err, &ce) || ce.Option != "WithClock" {
			t.Fatalf("err = %v, want a *ConfigError for WithClock", err)
		}
	})

	t.Run("a time window needs no call count", func(t *testing.T) {
		t.Parallel()

		cfg := good
		cfg.WindowCalls = 0
		cfg.WindowTime = time.Minute
		if _, err := resilience.NewCircuitBreaker("b", cfg); err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
	})

	t.Run("a time window takes min calls above window calls", func(t *testing.T) {
		t.Parallel()

		cfg := good
		cfg.MinCalls = 1000
		cfg.WindowTime = time.Minute
		if _, err := resilience.NewCircuitBreaker("b", cfg); err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
	})
}

func TestCircuitBreakerStartsClosedAndPassesCallsThrough(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	if got := f.cb.Name(); got != "breaker" {
		t.Errorf("Name() = %q, want breaker", got)
	}
	f.wantState(resilience.StateClosed)

	if err := f.succeed(); err != nil {
		t.Errorf("success: err = %v, want nil", err)
	}
	if err := f.fail(); !errors.Is(err, errBoom) {
		t.Errorf("failure: err = %v, want errBoom unchanged", err)
	}
}

func TestCircuitBreakerOpensOnlyOnceMinCallsAndTheRateAreReached(t *testing.T) {
	t.Parallel()

	t.Run("a failure below min calls does not open it", func(t *testing.T) {
		t.Parallel()

		f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 3 })
		_ = f.fail()
		_ = f.fail()
		f.wantState(resilience.StateClosed)
		_ = f.fail()
		f.wantState(resilience.StateOpen)
	})

	t.Run("a rate below the threshold does not open it", func(t *testing.T) {
		t.Parallel()

		f := newCircuit(t, func(c *resilience.CircuitConfig) { c.FailureRate = 0.75 })
		_ = f.succeed()
		_ = f.fail()
		_ = f.fail()
		f.wantState(resilience.StateClosed) // 2 of 3 is below 0.75
		_ = f.fail()
		f.wantState(resilience.StateOpen) // 3 of 4
	})

	t.Run("a rate equal to the threshold opens it", func(t *testing.T) {
		t.Parallel()

		f := newCircuit(t)
		_ = f.succeed()
		_ = f.fail()
		f.wantState(resilience.StateOpen)
	})

	t.Run("failures that left the window do not count", func(t *testing.T) {
		t.Parallel()

		f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 4; c.FailureRate = 0.75 })
		_ = f.fail()
		_ = f.succeed()
		_ = f.succeed()
		_ = f.succeed()
		_ = f.succeed() // the failure is pushed out of the window of 4
		f.wantState(resilience.StateClosed)
		if s := f.cb.Snapshot(); s.Calls != 4 || s.Failures != 0 {
			t.Errorf("snapshot = %+v, want 4 calls and no failure", s)
		}
	})
}

func TestCircuitBreakerOnATimeWindowForgetsOldFailures(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) {
		c.WindowCalls = 0
		c.WindowTime = 10 * time.Second
		c.MinCalls = 2
	})
	_ = f.fail()
	f.clock.Advance(11 * time.Second)
	_ = f.fail()
	f.wantState(resilience.StateClosed) // the first failure is outside the window
	if s := f.cb.Snapshot(); s.Calls != 1 || s.Failures != 1 {
		t.Errorf("snapshot = %+v, want 1 call and 1 failure", s)
	}
	_ = f.fail()
	f.wantState(resilience.StateOpen)
}

func TestCircuitBreakerRefusesWhileOpenWithTheTimeLeft(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	f.open()

	f.clock.Advance(20 * time.Second)
	ran := false
	err := f.cb.Do(context.Background(), func(context.Context) error { ran = true; return nil })
	re := wantRefusal(t, err)
	if ran {
		t.Error("the operation ran while the breaker was open")
	}
	if re.RetryAfter != 40*time.Second {
		t.Errorf("RetryAfter = %v, want 40s", re.RetryAfter)
	}
	if got := f.cb.Snapshot().Rejected; got != 1 {
		t.Errorf("Rejected = %d, want 1", got)
	}
}

func TestCircuitBreakerHalfOpensOnTheNextCallWithoutATimer(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	f.open()

	f.clock.Advance(time.Minute - time.Nanosecond)
	if got := f.cb.State(); got != resilience.StateOpen {
		t.Fatalf("State() = %q just before OpenFor, want open", got)
	}
	f.clock.Advance(time.Nanosecond)
	if got := f.clock.Pending(); got != 0 {
		t.Fatalf("Pending() = %d, want 0: the breaker owns no timer", got)
	}

	if err := f.succeed(); err != nil {
		t.Fatalf("the first call after OpenFor: err = %v, want nil", err)
	}
	if got := f.clock.Pending(); got != 0 {
		t.Errorf("Pending() = %d, want 0", got)
	}
	f.wantState(resilience.StateHalfOpen)
}

func TestCircuitBreakerClosesAfterEnoughSuccessfulTrials(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	f.open()
	f.clock.Advance(time.Minute)

	_ = f.succeed()
	f.wantState(resilience.StateHalfOpen)
	_ = f.succeed()
	f.wantState(resilience.StateClosed)

	if s := f.cb.Snapshot(); s.Calls != 0 || s.Failures != 0 || !s.OpenedAt.IsZero() {
		t.Errorf("snapshot = %+v, want an empty window and no OpenedAt", s)
	}
	_ = f.fail()
	f.wantState(resilience.StateClosed) // below MinCalls again
}

func TestCircuitBreakerReopensAtOnceOnAFailedTrial(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	f.open()
	f.clock.Advance(time.Minute)

	_ = f.succeed()
	f.wantState(resilience.StateHalfOpen)
	_ = f.fail()
	f.wantState(resilience.StateOpen)

	re := wantRefusal(t, f.succeed())
	if re.RetryAfter != time.Minute {
		t.Errorf("RetryAfter = %v, want a full minute from the reopening", re.RetryAfter)
	}
}

func TestCircuitBreakerRefusesTrialsBeyondHalfOpenCalls(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	f.open()
	f.clock.Advance(time.Minute)

	release := make(chan struct{})
	started := make(chan struct{}, 2)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			results <- f.cb.Do(context.Background(), func(context.Context) error {
				started <- struct{}{}
				<-release
				return nil
			})
		})
	}
	<-started
	<-started

	if got := f.cb.Snapshot().HalfOpenInFlight; got != 2 {
		t.Errorf("HalfOpenInFlight = %d, want 2", got)
	}
	ran := false
	err := f.cb.Do(context.Background(), func(context.Context) error { ran = true; return nil })
	re := wantRefusal(t, err)
	if ran || re.RetryAfter != 0 {
		t.Errorf("third trial: ran = %v, RetryAfter = %v, want a refusal with no RetryAfter", ran, re.RetryAfter)
	}

	close(release)
	wg.Wait()
	for range 2 {
		if err := <-results; err != nil {
			t.Errorf("trial err = %v, want nil", err)
		}
	}
	f.wantState(resilience.StateClosed)
}

func TestCircuitBreakerIgnoresACallersCancelledContext(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  func(context.Context) error
	}{
		{"the context error", func(ctx context.Context) error { return ctx.Err() }},
		{"a wrapped context error", func(ctx context.Context) error {
			return fmt.Errorf("calling: %w", ctx.Err())
		}},
		{"an unrelated error", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 1 })
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			err := f.cb.Do(ctx, func(ctx context.Context) error {
				if tt.err == nil {
					return errBoom
				}
				return tt.err(ctx)
			})
			if err == nil {
				t.Fatal("err = nil, want the operation's error")
			}
			wantState, wantCalls := resilience.StateClosed, 0
			if tt.err == nil {
				wantState, wantCalls = resilience.StateOpen, 1
			}
			if got := f.cb.State(); got != wantState {
				t.Errorf("State() = %q, want %q", got, wantState)
			}
			if s := f.cb.Snapshot(); s.Calls != wantCalls {
				t.Errorf("Calls = %d, want %d", s.Calls, wantCalls)
			}
		})
	}
}

func TestCircuitBreakerGivesBackTheSlotOfAnIgnoredTrial(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.HalfOpenCalls = 1 })
	f.open()
	f.clock.Advance(time.Minute)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := f.cb.Do(ctx, func(ctx context.Context) error { return ctx.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want Canceled", err)
	}
	f.wantState(resilience.StateHalfOpen)
	if got := f.cb.Snapshot().HalfOpenInFlight; got != 0 {
		t.Errorf("HalfOpenInFlight = %d, want 0", got)
	}

	if err := f.succeed(); err != nil {
		t.Errorf("next trial: err = %v, want nil: the slot was given back", err)
	}
	f.wantState(resilience.StateClosed)
}

func TestCircuitBreakerReleasesATrialSlotOnAPanic(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.HalfOpenCalls = 1 })
	f.open()
	f.clock.Advance(time.Minute)

	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v, want the panic to propagate", r)
			}
		}()
		_ = f.cb.Do(context.Background(), func(context.Context) error { panic("boom") })
	}()

	// The panic is a failed trial: the breaker is open again, and holds no slot.
	f.wantState(resilience.StateOpen)
	if got := f.cb.Snapshot().HalfOpenInFlight; got != 0 {
		t.Errorf("HalfOpenInFlight = %d, want 0", got)
	}
}

func TestCircuitBreakerCountsAPanicAsAFailureWhenClosed(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 1 })
	func() {
		defer func() { _ = recover() }()
		_ = f.cb.Do(context.Background(), func(context.Context) error { panic("boom") })
	}()
	f.wantState(resilience.StateOpen)
}

func TestCircuitBreakerDiscardsAStaleOutcome(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		move func(*circuitFixture)
		want resilience.State
	}{
		{"after a reset", func(f *circuitFixture) { f.cb.Reset() }, resilience.StateClosed},
		{"after an open", func(f *circuitFixture) { f.open() }, resilience.StateOpen},
		{"after a force", func(f *circuitFixture) { f.cb.ForceOpen() }, resilience.StateForcedOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 1 })
			release := make(chan struct{})
			started := make(chan struct{})
			result := make(chan error, 1)
			go func() {
				result <- f.cb.Do(context.Background(), func(context.Context) error {
					close(started)
					<-release
					return errBoom
				})
			}()
			<-started

			if tt.name == "after an open" {
				f.cb.ForceOpen()
				f.cb.Reset()
				_ = f.fail()
			} else {
				tt.move(f)
			}
			before := f.cb.Snapshot()
			close(release)
			if err := <-result; !errors.Is(err, errBoom) {
				t.Fatalf("err = %v, want errBoom", err)
			}

			after := f.cb.Snapshot()
			if after.State != before.State || after.Calls != before.Calls || after.Failures != before.Failures {
				t.Errorf("snapshot changed from %+v to %+v by a stale outcome", before, after)
			}
		})
	}
}

func TestCircuitBreakerForcedOpenRefusesUntilReset(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	f.cb.ForceOpen()
	f.wantState(resilience.StateForcedOpen)

	f.clock.Advance(24 * time.Hour)
	re := wantRefusal(t, f.succeed())
	if re.RetryAfter != 0 {
		t.Errorf("RetryAfter = %v, want 0", re.RetryAfter)
	}
	f.wantState(resilience.StateForcedOpen)

	f.cb.Reset()
	f.wantState(resilience.StateClosed)
	if err := f.succeed(); err != nil {
		t.Errorf("after Reset: err = %v, want nil", err)
	}
}

func TestCircuitBreakerResetEmptiesTheWindow(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 3 })
	_ = f.fail()
	_ = f.fail()
	f.cb.Reset()
	if s := f.cb.Snapshot(); s.Calls != 0 || s.Failures != 0 {
		t.Errorf("snapshot = %+v, want an empty window", s)
	}
	_ = f.fail()
	_ = f.fail()
	f.wantState(resilience.StateClosed)
}

func TestCircuitBreakerDefaultPredicateIgnoresRefusalsButCountsTimeouts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		err       error
		wantState resilience.State
	}{
		{"circuit refusal", resilience.NewRefusal("inner", resilience.ReasonCircuitOpen), resilience.StateClosed},
		{"rate limit refusal", resilience.NewRefusal("inner", resilience.ReasonRateLimit), resilience.StateClosed},
		{"bulkhead refusal", resilience.NewRefusal("inner", resilience.ReasonBulkheadFull), resilience.StateClosed},
		{"wrapped refusal", fmt.Errorf("w: %w", resilience.NewRefusal("i", resilience.ReasonRateLimit)), resilience.StateClosed},
		{"timeout", resilience.NewRefusal("inner", resilience.ReasonTimeout), resilience.StateOpen},
		{"plain error", errBoom, resilience.StateOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 1 })
			_ = f.cb.Do(context.Background(), func(context.Context) error { return tt.err })
			f.wantState(tt.wantState)
		})
	}
}

func TestCircuitBreakerOpensWithMinCallsEqualToWindowCalls(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 4 })
	for range 3 {
		_ = f.fail()
	}
	f.wantState(resilience.StateClosed)
	_ = f.fail()
	f.wantState(resilience.StateOpen)
}

func TestCircuitBreakerIgnoresARefusalThePredicateRejects(t *testing.T) {
	t.Parallel()

	always := func(verdict bool) func(resilience.Attempt) bool {
		return func(resilience.Attempt) bool { return verdict }
	}
	predicates := []struct {
		name             string
		configured, call func(resilience.Attempt) bool
		refusal          string // how a refusal other than a timeout counts
		timeout          string // how a timeout counts
	}{
		{"default", nil, nil, "ignored", "failure"},
		{"configured false", always(false), nil, "ignored", "success"},
		{"configured true", always(true), nil, "failure", "failure"},
		{"call false", always(true), always(false), "ignored", "success"},
		{"call true", always(false), always(true), "failure", "failure"},
	}
	errs := []struct {
		name    string
		err     error
		timeout bool
	}{
		{"circuit open", resilience.NewRefusal("inner", resilience.ReasonCircuitOpen), false},
		{"rate limit", resilience.NewRefusal("inner", resilience.ReasonRateLimit), false},
		{"bulkhead full", resilience.NewRefusal("inner", resilience.ReasonBulkheadFull), false},
		{"wrapped", fmt.Errorf("w: %w", resilience.NewRefusal("inner", resilience.ReasonBulkheadWait)), false},
		{"timeout", resilience.NewRefusal("inner", resilience.ReasonTimeout), true},
	}
	closed := map[string]resilience.CircuitSnapshot{
		"ignored": {State: resilience.StateClosed},
		"success": {State: resilience.StateClosed, Calls: 1},
		"failure": {State: resilience.StateClosed, Calls: 1, Failures: 1, FailureRate: 1},
	}
	trial := map[string]resilience.State{
		"ignored": resilience.StateHalfOpen,
		"success": resilience.StateClosed,
		"failure": resilience.StateOpen,
	}

	for _, p := range predicates {
		for _, e := range errs {
			t.Run(p.name+"/"+e.name, func(t *testing.T) {
				t.Parallel()

				want := p.refusal
				if e.timeout {
					want = p.timeout
				}
				ctx := context.Background()
				if p.call != nil {
					ctx = resilience.WithFailurePredicate(ctx, p.call)
				}
				op := func(context.Context) error { return e.err }

				f := newCircuit(t, func(c *resilience.CircuitConfig) {
					c.HalfOpenCalls = 1
					c.FailurePredicate = p.configured
				})
				if err := f.cb.Do(ctx, op); !errors.Is(err, e.err) {
					t.Errorf("err = %v, want %v unchanged", err, e.err)
				}
				if got := f.cb.Snapshot(); got != closed[want] {
					t.Errorf("closed: snapshot = %+v, want %+v", got, closed[want])
				}

				f.cb.Reset()
				for range 2 {
					_ = f.cb.Do(resilience.WithFailurePredicate(ctx, always(true)), op)
				}
				f.wantState(resilience.StateOpen)
				f.clock.Advance(time.Minute)

				_ = f.cb.Do(ctx, op)
				f.wantState(trial[want])
				if want != "ignored" {
					return
				}
				if err := f.succeed(); err != nil {
					t.Errorf("next trial: err = %v, want nil: the slot was given back", err)
				}
				f.wantState(resilience.StateClosed)
			})
		}
	}
}

func TestCircuitBreakerFailurePredicateRunsOnlyForFailedAttempts(t *testing.T) {
	t.Parallel()

	var seen []error
	f := newCircuit(t, func(c *resilience.CircuitConfig) {
		c.MinCalls = 1
		c.FailureRate = 0.3
		c.FailurePredicate = func(a resilience.Attempt) bool {
			seen = append(seen, a.Err)
			return !errors.Is(a.Err, errNotCounted)
		}
	})
	_ = f.succeed()
	_ = f.cb.Do(context.Background(), func(context.Context) error { return errNotCounted })
	f.wantState(resilience.StateClosed)
	_ = f.fail()
	f.wantState(resilience.StateOpen)

	if len(seen) != 2 || !errors.Is(seen[0], errNotCounted) || !errors.Is(seen[1], errBoom) {
		t.Errorf("predicate saw %v, want the two failed attempts only", seen)
	}
}

var errNotCounted = errors.New("not counted")

func TestCircuitBreakerCallOverrideAppliesToOneCall(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 1 })

	var opCtx context.Context
	ctx := resilience.WithFailurePredicate(context.Background(), func(resilience.Attempt) bool { return false })
	err := f.cb.Do(ctx, func(ctx context.Context) error { opCtx = ctx; return errBoom })
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want errBoom", err)
	}
	f.wantState(resilience.StateClosed)

	// The operation's context carries no override, so a breaker it calls uses its own predicate.
	inner := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 1 })
	_ = inner.cb.Do(opCtx, func(context.Context) error { return errBoom })
	inner.wantState(resilience.StateOpen)

	// The next call, without the override, uses the configured predicate.
	_ = f.fail()
	f.wantState(resilience.StateOpen)
}

func TestCircuitBreakerNilOverrideRemovesAnEarlierOne(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 1 })
	ctx := resilience.WithFailurePredicate(context.Background(), func(resilience.Attempt) bool { return false })
	ctx = resilience.WithFailurePredicate(ctx, nil)
	_ = f.cb.Do(ctx, func(context.Context) error { return errBoom })
	f.wantState(resilience.StateOpen)
}

func TestCircuitBreakerSnapshot(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 4; c.FailureRate = 1 })
	_ = f.succeed()
	_ = f.fail()
	_ = f.fail()

	s := f.cb.Snapshot()
	want := resilience.CircuitSnapshot{State: resilience.StateClosed, Calls: 3, Failures: 2, FailureRate: 2.0 / 3}
	if s != want {
		t.Errorf("snapshot = %+v, want %+v", s, want)
	}

	f.cb.ForceOpen()
	_ = f.succeed()
	s = f.cb.Snapshot()
	if s.State != resilience.StateForcedOpen || s.Rejected != 1 || !s.OpenedAt.Equal(f.clock.Now()) {
		t.Errorf("snapshot = %+v, want forced-open, 1 rejected, opened now", s)
	}
}

func TestCircuitBreakerEmitsEventsInOrder(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	f.open()
	_ = f.succeed() // refused
	f.clock.Advance(time.Minute)
	f.cb.State() // a read causes the half-open event
	_ = f.succeed()
	_ = f.succeed()
	f.cb.ForceOpen()
	f.cb.Reset()

	type step struct {
		kind     resilience.EventKind
		from, to resilience.State
	}
	want := []step{
		{resilience.EventCircuitState, resilience.StateClosed, resilience.StateOpen},
		{resilience.EventRefused, "", ""},
		{resilience.EventCircuitState, resilience.StateOpen, resilience.StateHalfOpen},
		{resilience.EventCircuitState, resilience.StateHalfOpen, resilience.StateClosed},
		{resilience.EventCircuitState, resilience.StateClosed, resilience.StateForcedOpen},
		{resilience.EventCircuitState, resilience.StateForcedOpen, resilience.StateClosed},
	}
	got := f.events.all()
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %d events", f.events.kinds(), len(want))
	}
	for i, w := range want {
		e := got[i]
		if e.Kind != w.kind || e.PreviousState != w.from || e.State != w.to || e.Policy != "breaker" {
			t.Errorf("event %d = %+v, want %+v", i, e, w)
		}
	}

	refused := got[1]
	re := wantRefusal(t, refused.Err)
	if re.RetryAfter != time.Minute {
		t.Errorf("refused event RetryAfter = %v, want 1m", re.RetryAfter)
	}
	if !got[2].Time.Equal(f.clock.Now()) {
		t.Errorf("half-open event time = %v, want %v", got[2].Time, f.clock.Now())
	}
}

func TestCircuitBreakerListenersMayReadTheBreaker(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.MinCalls = 1 })
	var states []resilience.State
	cb, err := resilience.NewCircuitBreaker("reader", resilience.CircuitConfig{
		FailureRate: 1, WindowCalls: 1, MinCalls: 1, OpenFor: time.Minute, HalfOpenCalls: 1,
	}, resilience.WithClock(f.clock), resilience.WithListener(func(resilience.Event) {
		// A listener called under the breaker's lock would deadlock here.
		states = append(states, f.cb.State())
	}))
	if err != nil {
		t.Fatal(err)
	}
	_ = cb.Do(context.Background(), func(context.Context) error { return errBoom })
	if len(states) != 1 {
		t.Errorf("listener calls = %d, want 1", len(states))
	}
}

func TestCircuitBreakerConcurrentCalls(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) {
		c.WindowCalls = 20
		c.MinCalls = 10
		c.FailureRate = 0.9
	})
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			_ = f.cb.Do(context.Background(), func(context.Context) error {
				if i%2 == 0 {
					return errBoom
				}
				return nil
			})
			f.cb.Snapshot()
			f.cb.State()
			if i%10 == 0 {
				f.cb.Reset()
			}
		})
	}
	wg.Wait()

	s := f.cb.Snapshot()
	if s.State != resilience.StateClosed {
		t.Errorf("State = %q, want closed: half the calls succeed", s.State)
	}
	if s.HalfOpenInFlight != 0 {
		t.Errorf("HalfOpenInFlight = %d, want 0", s.HalfOpenInFlight)
	}
}

func TestCircuitBreakerIsAPolicy(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	var p resilience.Policy = f.cb
	v, err := resilience.Execute(context.Background(), p, func(context.Context) (int, error) { return 7, nil })
	if v != 7 || err != nil {
		t.Errorf("Execute = (%d, %v), want (7, nil)", v, err)
	}
}

func TestCircuitBreakerResetAndForceOpenEmitOneEventFromAnOpenBreakerPastItsTime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		move func(*resilience.CircuitBreaker)
		want resilience.State
	}{
		{"reset", (*resilience.CircuitBreaker).Reset, resilience.StateClosed},
		{"force open", (*resilience.CircuitBreaker).ForceOpen, resilience.StateForcedOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newCircuit(t)
			f.open()
			f.clock.Advance(time.Hour)
			before := len(f.events.all())

			tt.move(f.cb)

			got := f.events.all()[before:]
			if len(got) != 1 {
				t.Fatalf("events = %v, want one state change", got)
			}
			if e := got[0]; e.Kind != resilience.EventCircuitState ||
				e.PreviousState != resilience.StateOpen || e.State != tt.want {
				t.Errorf("event = %+v, want open to %s", e, tt.want)
			}
		})
	}
}

func TestCircuitBreakerEmptySnapshotHasAZeroFailureRate(t *testing.T) {
	t.Parallel()

	f := newCircuit(t)
	if s := f.cb.Snapshot(); s.FailureRate != 0 {
		t.Errorf("FailureRate = %v, want 0", s.FailureRate)
	}
}

func TestCircuitBreakerCountsFinishedTrialsAgainstTheirSlots(t *testing.T) {
	t.Parallel()

	f := newCircuit(t) // two trial slots
	f.open()
	f.clock.Advance(time.Minute)

	if err := f.succeed(); err != nil {
		t.Fatalf("first trial: err = %v, want nil", err)
	}
	release := make(chan struct{})
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- f.cb.Do(context.Background(), func(context.Context) error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started

	// One trial has succeeded and one is running: both slots are taken.
	_ = wantRefusal(t, f.succeed())

	close(release)
	if err := <-result; err != nil {
		t.Errorf("second trial: err = %v, want nil", err)
	}
	f.wantState(resilience.StateClosed)
}

func TestCircuitBreakerDiscardsAnOutcomeAdmittedBeforeItOpened(t *testing.T) {
	t.Parallel()

	f := newCircuit(t, func(c *resilience.CircuitConfig) { c.HalfOpenCalls = 1 })
	release := make(chan struct{})
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- f.cb.Do(context.Background(), func(context.Context) error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started

	f.open()
	f.clock.Advance(time.Minute)
	f.wantState(resilience.StateHalfOpen)

	close(release)
	if err := <-result; err != nil {
		t.Fatalf("err = %v, want nil", err)
	}

	// The late success belongs to the closed breaker: it neither closes this one nor takes a slot.
	f.wantState(resilience.StateHalfOpen)
	if got := f.cb.Snapshot().HalfOpenInFlight; got != 0 {
		t.Errorf("HalfOpenInFlight = %d, want 0", got)
	}
}
