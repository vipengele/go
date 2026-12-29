package resilience_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/resilience"
)

// limiterFixture is a limiter on a manual clock with a recorder of its events.
type limiterFixture struct {
	t      *testing.T
	clock  *clocktest.Manual
	events *recorder
	rl     *resilience.RateLimiter
}

// newLimiter returns a fixture whose limiter refreshes 2 permits per second, holds 1 above that
// and lets a call wait up to 3 seconds.
func newLimiter(t *testing.T, mutate ...func(*resilience.RateLimitConfig)) *limiterFixture {
	t.Helper()

	cfg := resilience.RateLimitConfig{Permits: 2, Period: time.Second, Burst: 1, MaxWait: 3 * time.Second}
	for _, m := range mutate {
		m(&cfg)
	}

	f := &limiterFixture{t: t, clock: newManual(), events: &recorder{}}
	rl, err := resilience.NewRateLimiter("limiter", cfg,
		resilience.WithClock(f.clock), resilience.WithListener(f.events.listen))
	if err != nil {
		t.Fatalf("NewRateLimiter: %v", err)
	}
	f.rl = rl
	return f
}

func wantRateRefusal(t *testing.T, err error, permits int, retryAfter time.Duration) {
	t.Helper()

	var re *resilience.RefusalError
	if !errors.As(err, &re) {
		t.Fatalf("error = %v, want a *RefusalError", err)
	}
	if re.Policy != "limiter" || re.Reason != resilience.ReasonRateLimit || re.Permits != permits || re.RetryAfter != retryAfter {
		t.Errorf("refusal = %+v, want policy limiter, reason rate limit, %d permits, retry after %v", re, permits, retryAfter)
	}
}

func TestRateLimiterAdmitsCallsWithinTheRateAndBurst(t *testing.T) {
	t.Parallel()

	f := newLimiter(t)
	for range 3 {
		if err := f.rl.Acquire(context.Background(), 1); err != nil {
			t.Fatalf("Acquire: %v", err)
		}
	}
	if f.clock.Pending() != 0 {
		t.Errorf("Pending = %d, want 0", f.clock.Pending())
	}
	if got := f.events.kinds(); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}
}

func TestRateLimiterWaitsForPermitsAndReportsTheWait(t *testing.T) {
	t.Parallel()

	f := newLimiter(t)
	if err := f.rl.Acquire(context.Background(), 3); err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- f.rl.Acquire(context.Background(), 1) }()
	waitPending(t, f.clock, 1)

	f.clock.Advance(500 * time.Millisecond)
	if err := <-done; err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	events := f.events.all()
	if len(events) != 1 {
		t.Fatalf("events = %v, want one", events)
	}
	e := events[0]
	if e.Kind != resilience.EventRateLimitWaited || e.Policy != "limiter" || e.Delay != 500*time.Millisecond || e.Err != nil {
		t.Errorf("event = %+v, want a rate limit waited event of 500ms", e)
	}
}

func TestRateLimiterQueuesCallersBehindEachOther(t *testing.T) {
	t.Parallel()

	f := newLimiter(t, func(c *resilience.RateLimitConfig) { c.Burst = 0 })
	if err := f.rl.Acquire(context.Background(), 2); err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	first := make(chan error, 1)
	go func() { first <- f.rl.Acquire(context.Background(), 2) }()
	waitPending(t, f.clock, 1)
	second := make(chan error, 1)
	go func() { second <- f.rl.Acquire(context.Background(), 1) }()
	waitPending(t, f.clock, 2)

	f.clock.Advance(time.Second)
	if err := <-first; err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	select {
	case err := <-second:
		t.Fatalf("second Acquire returned %v before its turn", err)
	default:
	}

	f.clock.Advance(500 * time.Millisecond)
	if err := <-second; err != nil {
		t.Fatalf("second Acquire: %v", err)
	}
}

func TestRateLimiterRefusesAWaitBeyondMaxWait(t *testing.T) {
	t.Parallel()

	f := newLimiter(t, func(c *resilience.RateLimitConfig) { c.MaxWait = time.Second })
	if err := f.rl.Acquire(context.Background(), 3); err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	err := f.rl.Acquire(context.Background(), 3)
	wantRateRefusal(t, err, 3, 1500*time.Millisecond)
	if f.clock.Pending() != 0 {
		t.Errorf("Pending = %d, want 0", f.clock.Pending())
	}

	// A refusal takes nothing: the refused call's permits do not delay the next one.
	done := make(chan error, 1)
	go func() { done <- f.rl.Acquire(context.Background(), 1) }()
	waitPending(t, f.clock, 1)
	f.clock.Advance(500 * time.Millisecond)
	if err := <-done; err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	got := f.events.kinds()
	want := []resilience.EventKind{resilience.EventRefused, resilience.EventRateLimitWaited}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("events = %v, want %v", got, want)
	}
	if e := f.events.all()[0]; e.Err != err {
		t.Errorf("refused event Err = %v, want the returned refusal", e.Err)
	}
}

func TestRateLimiterRefusesMoreThanItCanHold(t *testing.T) {
	t.Parallel()

	f := newLimiter(t, func(c *resilience.RateLimitConfig) { c.MaxWait = time.Hour })

	wantRateRefusal(t, f.rl.Acquire(context.Background(), 4), 4, 0)
	wantRateRefusal(t, f.rl.TryAcquire(4), 4, 0)
	if err := f.rl.Acquire(context.Background(), 3); err != nil {
		t.Errorf("Acquire(3): %v", err)
	}
}

func TestRateLimiterTakesNoPermitsForAnEndedContext(t *testing.T) {
	t.Parallel()

	f := newLimiter(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	err := f.rl.Do(ctx, func(context.Context) error { called = true; return nil })
	if !errors.Is(err, context.Canceled) || called {
		t.Errorf("Do = %v (operation ran: %v), want context.Canceled and no call", err, called)
	}

	expired, stop := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer stop()
	if err := f.rl.Acquire(expired, 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Acquire = %v, want context.DeadlineExceeded", err)
	}
	if err := f.rl.TryAcquire(3); err != nil {
		t.Errorf("TryAcquire: %v, want all permits available", err)
	}
	if got := f.events.kinds(); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}
}

func TestRateLimiterCancelledWaitGivesItsPermitsBack(t *testing.T) {
	t.Parallel()

	f := newLimiter(t, func(c *resilience.RateLimitConfig) { c.Burst = 0; c.Permits = 1 })
	if err := f.rl.Acquire(context.Background(), 1); err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.rl.Acquire(ctx, 1) }()
	waitPending(t, f.clock, 1)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire = %v, want context.Canceled", err)
	}

	// The cancelled call's permit is back: a later call waits one second, not two.
	next := make(chan error, 1)
	go func() { next <- f.rl.Acquire(context.Background(), 1) }()
	waitPending(t, f.clock, 1)
	f.clock.Advance(time.Second)
	if err := <-next; err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	for _, k := range f.events.kinds() {
		if k == resilience.EventRefused {
			t.Errorf("events = %v, want no refusal", f.events.kinds())
		}
	}
}

func TestRateLimiterTryAcquireNeverWaits(t *testing.T) {
	t.Parallel()

	f := newLimiter(t)
	if err := f.rl.TryAcquire(3); err != nil {
		t.Fatalf("TryAcquire: %v", err)
	}

	wantRateRefusal(t, f.rl.TryAcquire(1), 1, 500*time.Millisecond)
	if f.clock.Pending() != 0 {
		t.Errorf("Pending = %d, want 0", f.clock.Pending())
	}

	f.clock.Advance(500 * time.Millisecond)
	if err := f.rl.TryAcquire(1); err != nil {
		t.Errorf("TryAcquire: %v", err)
	}
	if got := f.events.kinds(); len(got) != 1 || got[0] != resilience.EventRefused {
		t.Errorf("events = %v, want one refusal", got)
	}
}

func TestRateLimiterDoRunsTheOperationAfterThePermit(t *testing.T) {
	t.Parallel()

	f := newLimiter(t, func(c *resilience.RateLimitConfig) { c.Permits = 1; c.Burst = 0; c.MaxWait = 0 })
	calls := 0
	op := func(context.Context) error { calls++; return errBoom }

	if err := f.rl.Do(context.Background(), op); err != errBoom {
		t.Errorf("Do = %v, want the operation's error", err)
	}
	err := f.rl.Do(context.Background(), op)
	wantRateRefusal(t, err, 1, time.Second)
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
	if got := f.events.kinds(); len(got) != 1 || got[0] != resilience.EventRefused {
		t.Errorf("events = %v, want one refusal", got)
	}
}

func TestRateLimiterIsAPolicy(t *testing.T) {
	t.Parallel()

	var p resilience.Policy = newLimiter(t).rl
	if p.Name() != "limiter" {
		t.Errorf("Name = %q, want limiter", p.Name())
	}
}

func TestRateLimiterRejectsAnInvalidPermitCount(t *testing.T) {
	t.Parallel()

	f := newLimiter(t)
	for _, n := range []int{0, -1} {
		var ce *resilience.ConfigError
		if err := f.rl.Acquire(context.Background(), n); !errors.As(err, &ce) || ce.Option != "n" {
			t.Errorf("Acquire(%d) = %v, want a *ConfigError for n", n, err)
		}
		if err := f.rl.TryAcquire(n); !errors.As(err, &ce) || ce.Option != "n" {
			t.Errorf("TryAcquire(%d) = %v, want a *ConfigError for n", n, err)
		}
	}
	if got := f.events.kinds(); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}
}

func TestNewRateLimiterRejectsInvalidSettings(t *testing.T) {
	t.Parallel()

	valid := resilience.RateLimitConfig{Permits: 1, Period: time.Second}
	tests := []struct {
		name   string
		policy string
		mutate func(*resilience.RateLimitConfig)
		opts   []resilience.Option
		option string
	}{
		{name: "empty name", policy: "", option: "name"},
		{name: "no permits", policy: "l", mutate: func(c *resilience.RateLimitConfig) { c.Permits = 0 }, option: "Permits"},
		{name: "no period", policy: "l", mutate: func(c *resilience.RateLimitConfig) { c.Period = 0 }, option: "Period"},
		{name: "negative period", policy: "l", mutate: func(c *resilience.RateLimitConfig) { c.Period = -1 }, option: "Period"},
		{name: "negative burst", policy: "l", mutate: func(c *resilience.RateLimitConfig) { c.Burst = -1 }, option: "Burst"},
		{name: "overflowing burst", policy: "l", mutate: func(c *resilience.RateLimitConfig) { c.Burst = int(^uint(0) >> 1) }, option: "Burst"},
		{name: "refill time overflows", policy: "l", mutate: func(c *resilience.RateLimitConfig) { c.Period = time.Duration(1<<63 - 1) }, option: "Period"},
		{name: "negative max wait", policy: "l", mutate: func(c *resilience.RateLimitConfig) { c.MaxWait = -1 }, option: "MaxWait"},
		{name: "nil clock", policy: "l", opts: []resilience.Option{resilience.WithClock(nil)}, option: "WithClock"},
		{name: "nil listener", policy: "l", opts: []resilience.Option{resilience.WithListener(nil)}, option: "WithListener"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := valid
			if tt.mutate != nil {
				tt.mutate(&cfg)
			}
			rl, err := resilience.NewRateLimiter(tt.policy, cfg, tt.opts...)
			var ce *resilience.ConfigError
			if !errors.As(err, &ce) || ce.Option != tt.option {
				t.Fatalf("NewRateLimiter = %v, want a *ConfigError for %s", err, tt.option)
			}
			if rl != nil {
				t.Error("NewRateLimiter returned a limiter with its error")
			}
		})
	}
}

func TestRateLimiterIsSafeForConcurrentUse(t *testing.T) {
	t.Parallel()

	f := newLimiter(t, func(c *resilience.RateLimitConfig) { c.Permits = 10; c.Burst = 0; c.MaxWait = 0 })

	var admitted, refused atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := f.rl.Do(context.Background(), func(context.Context) error { return nil })
			var re *resilience.RefusalError
			if err == nil {
				admitted.Add(1)
			} else if errors.As(err, &re) {
				refused.Add(1)
			}
		}()
	}
	wg.Wait()

	if admitted.Load() != 10 || refused.Load() != 40 {
		t.Errorf("admitted %d and refused %d, want 10 and 40", admitted.Load(), refused.Load())
	}
	if got := len(f.events.all()); got != 40 {
		t.Errorf("events = %d, want 40 refusals", got)
	}
}
