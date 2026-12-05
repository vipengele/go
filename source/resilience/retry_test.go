package resilience_test

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/resilience"
)

var errBoom = errors.New("boom")

// recorder is a Listener that keeps the events it receives.
type recorder struct {
	mu     sync.Mutex
	events []resilience.Event
}

func (r *recorder) listen(e resilience.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) kinds() []resilience.EventKind {
	r.mu.Lock()
	defer r.mu.Unlock()
	kinds := make([]resilience.EventKind, len(r.events))
	for i, e := range r.events {
		kinds[i] = e.Kind
	}
	return kinds
}

func (r *recorder) all() []resilience.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]resilience.Event(nil), r.events...)
}

func fixed(t *testing.T, d time.Duration) resilience.Backoff {
	t.Helper()

	b, err := resilience.FixedBackoff(d)
	if err != nil {
		t.Fatalf("FixedBackoff: %v", err)
	}
	return b
}

func mustRetry(
	t *testing.T, cfg resilience.RetryConfig, opts ...resilience.Option,
) resilience.Policy {
	t.Helper()

	p, err := resilience.NewRetry("retry", cfg, opts...)
	if err != nil {
		t.Fatalf("NewRetry: %v", err)
	}
	return p
}

// waitPending returns once the manual clock has n pending waits. It yields instead of sleeping,
// and fails the test when the waits never appear.
func waitPending(t *testing.T, m *clocktest.Manual, n int) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for m.Pending() != n {
		if time.Now().After(deadline) {
			t.Fatalf("pending = %d, want %d", m.Pending(), n)
		}
		runtime.Gosched()
	}
}

// goDo runs p.Do in its own goroutine and returns a channel carrying its error.
func goDo(ctx context.Context, p resilience.Policy, op func(context.Context) error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- p.Do(ctx, op) }()
	return result
}

func wantConfigError(t *testing.T, p resilience.Policy, err error, policy, option string) {
	t.Helper()

	var ce *resilience.ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want a *ConfigError", err)
	}
	if ce.Policy != policy || ce.Option != option {
		t.Errorf("config error = %+v, want policy %q, option %s", ce, policy, option)
	}
	if p != nil {
		t.Errorf("policy = %v, want nil alongside an error", p)
	}
}

func TestNewRetryRejectsInvalidConfigurations(t *testing.T) {
	t.Parallel()

	valid := resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, time.Second)}
	tests := []struct {
		name       string
		policy     string
		cfg        resilience.RetryConfig
		opts       []resilience.Option
		wantOption string
	}{
		{"empty name", "", valid, nil, "name"},
		{"zero attempts", "retry", resilience.RetryConfig{Backoff: valid.Backoff}, nil, "MaxAttempts"},
		{"negative attempts", "retry", resilience.RetryConfig{MaxAttempts: -1, Backoff: valid.Backoff}, nil, "MaxAttempts"},
		{"nil backoff", "retry", resilience.RetryConfig{MaxAttempts: 3}, nil, "Backoff"},
		{"nil clock", "retry", valid, []resilience.Option{resilience.WithClock(nil)}, "WithClock"},
		{"nil listener", "retry", valid, []resilience.Option{resilience.WithListener(nil)}, "WithListener"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p, err := resilience.NewRetry(tt.policy, tt.cfg, tt.opts...)
			wantConfigError(t, p, err, tt.policy, tt.wantOption)
		})
	}
}

func TestRetryName(t *testing.T) {
	t.Parallel()

	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 1, Backoff: fixed(t, 0)})
	if got := p.Name(); got != "retry" {
		t.Errorf("Name() = %q, want retry", got)
	}
}

func TestRetrySuccessOnTheFirstTryEmitsNoRetry(t *testing.T) {
	t.Parallel()

	var rec recorder
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, time.Second)},
		resilience.WithClock(newManual()), resilience.WithListener(rec.listen))

	calls := 0
	err := p.Do(context.Background(), func(context.Context) error {
		calls++
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("Do = %v after %d calls, want nil after 1", err, calls)
	}
	want := []resilience.EventKind{resilience.EventAttemptStarted, resilience.EventAttemptFinished}
	if got := rec.kinds(); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

func TestRetrySucceedsAfterRetriesWithTheBackoffDelays(t *testing.T) {
	t.Parallel()

	manual := newManual()
	var rec recorder
	backoff, err := resilience.ExponentialBackoff(time.Second, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 4, Backoff: backoff},
		resilience.WithClock(manual), resilience.WithListener(rec.listen))

	calls := 0
	result := goDo(context.Background(), p, func(context.Context) error {
		calls++
		if calls < 3 {
			return errBoom
		}
		return nil
	})

	waitPending(t, manual, 1)
	manual.Advance(time.Second - time.Nanosecond)
	if got := manual.Pending(); got != 1 {
		t.Fatalf("pending = %d before the first delay has passed, want 1", got)
	}
	manual.Advance(time.Nanosecond)

	waitPending(t, manual, 1)
	manual.Advance(2 * time.Second)

	if err := <-result; err != nil {
		t.Fatalf("Do = %v, want nil", err)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3", calls)
	}

	var got []string
	var delays []time.Duration
	for _, e := range rec.all() {
		got = append(got, string(e.Kind))
		if e.Kind == resilience.EventRetry {
			delays = append(delays, e.Delay)
			if !errors.Is(e.Err, errBoom) || !errors.Is(e.Attempt.Err, errBoom) {
				t.Errorf("retry event Err = %v, Attempt.Err = %v, want the failed attempt's error", e.Err, e.Attempt.Err)
			}
		}
		if e.Policy != "retry" {
			t.Errorf("event policy = %q, want retry", e.Policy)
		}
	}
	want := []string{
		"attempt started", "attempt finished", "retry",
		"attempt started", "attempt finished", "retry",
		"attempt started", "attempt finished",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
	if wantDelays := []time.Duration{time.Second, 2 * time.Second}; !reflect.DeepEqual(delays, wantDelays) {
		t.Errorf("retry delays = %v, want %v", delays, wantDelays)
	}
	numbers := []int{}
	for _, e := range rec.all() {
		if e.Kind == resilience.EventAttemptStarted {
			numbers = append(numbers, e.Attempt.Number)
		}
	}
	if !reflect.DeepEqual(numbers, []int{1, 2, 3}) {
		t.Errorf("attempt numbers = %v, want [1 2 3]", numbers)
	}
	if got := manual.Pending(); got != 0 {
		t.Errorf("pending = %d after Do, want 0", got)
	}
}

func TestRetryExhaustionReturnsTheLastErrorAndEmitsExhausted(t *testing.T) {
	t.Parallel()

	manual := newManual()
	var rec recorder
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 2, Backoff: fixed(t, time.Second)},
		resilience.WithClock(manual), resilience.WithListener(rec.listen))

	calls := 0
	result := goDo(context.Background(), p, func(context.Context) error {
		calls++
		if calls == 1 {
			return errors.New("first")
		}
		return errBoom
	})
	waitPending(t, manual, 1)
	manual.Advance(time.Second)

	if err := <-result; err != errBoom {
		t.Fatalf("Do = %v, want the last error unchanged", err)
	}
	events := rec.all()
	last := events[len(events)-1]
	if last.Kind != resilience.EventRetryExhausted || last.Attempt.Number != 2 || last.Err != errBoom {
		t.Errorf("last event = %+v, want retry exhausted for attempt 2 with the last error", last)
	}
	if last.Delay != 0 {
		t.Errorf("exhausted event Delay = %v, want 0", last.Delay)
	}
}

func TestRetryWithASingleAttemptNeverWaits(t *testing.T) {
	t.Parallel()

	manual := newManual()
	var rec recorder
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 1, Backoff: fixed(t, time.Second)},
		resilience.WithClock(manual), resilience.WithListener(rec.listen))

	if err := p.Do(context.Background(), func(context.Context) error { return errBoom }); err != errBoom {
		t.Fatalf("Do = %v, want the error", err)
	}
	want := []resilience.EventKind{
		resilience.EventAttemptStarted, resilience.EventAttemptFinished, resilience.EventRetryExhausted,
	}
	if got := rec.kinds(); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

func TestRetryDecliningPredicateStopsWithoutAnExhaustedEvent(t *testing.T) {
	t.Parallel()

	var rec recorder
	var seen []int
	p := mustRetry(t, resilience.RetryConfig{
		MaxAttempts: 3,
		Backoff:     fixed(t, time.Second),
		Predicate: func(a resilience.Attempt) bool {
			seen = append(seen, a.Number)
			return false
		},
	}, resilience.WithClock(newManual()), resilience.WithListener(rec.listen))

	if err := p.Do(context.Background(), func(context.Context) error { return errBoom }); err != errBoom {
		t.Fatalf("Do = %v, want the error unchanged", err)
	}
	if !reflect.DeepEqual(seen, []int{1}) {
		t.Errorf("predicate saw attempts %v, want [1]", seen)
	}
	for _, k := range rec.kinds() {
		if k == resilience.EventRetry || k == resilience.EventRetryExhausted {
			t.Errorf("events = %v, want no retry or exhausted event", rec.kinds())
		}
	}
}

func TestRetryPredicateSeesTheFailedAttempt(t *testing.T) {
	t.Parallel()

	manual := newManual()
	var seen []resilience.Attempt
	p := mustRetry(t, resilience.RetryConfig{
		MaxAttempts: 2,
		Backoff:     fixed(t, 0),
		Predicate: func(a resilience.Attempt) bool {
			seen = append(seen, a)
			return true
		},
	}, resilience.WithClock(manual))

	_ = p.Do(context.Background(), func(context.Context) error {
		manual.Advance(time.Second)
		return errBoom
	})
	if len(seen) != 2 {
		t.Fatalf("predicate ran %d times, want 2", len(seen))
	}
	if seen[0].Number != 1 || seen[0].Err != errBoom || seen[0].Duration != time.Second {
		t.Errorf("first attempt = %+v, want number 1, the error and 1s", seen[0])
	}
}

func TestRetryRetriesATimeoutRefusal(t *testing.T) {
	t.Parallel()

	timeout := resilience.NewRefusal("timeout", resilience.ReasonTimeout)
	calls := 0
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, 0)},
		resilience.WithClock(newManual()))

	err := p.Do(context.Background(), func(context.Context) error {
		calls++
		if calls < 3 {
			return timeout
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Errorf("Do = %v after %d calls, want nil after 3", err, calls)
	}
}

func TestRetryNeverRetriesAnotherRefusal(t *testing.T) {
	t.Parallel()

	reasons := []resilience.Reason{
		resilience.ReasonCircuitOpen, resilience.ReasonRateLimit, resilience.ReasonBulkheadFull,
		resilience.ReasonBulkheadWait,
		resilience.Reason("custom"),
	}
	for _, reason := range reasons {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()

			refusal := resilience.NewRefusal("other", reason)
			yes := func(resilience.Attempt) bool { return true }
			p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 5, Backoff: fixed(t, 0), Predicate: yes},
				resilience.WithClock(newManual()))
			ctx := resilience.WithRetryPredicate(context.Background(), yes)
			ctx = resilience.WithRetryDelay(ctx, func(resilience.Attempt) (time.Duration, bool) { return 0, true })

			calls := 0
			err := p.Do(ctx, func(context.Context) error {
				calls++
				return refusal
			})
			if err != error(refusal) || calls != 1 {
				t.Errorf("Do = %v after %d calls, want the refusal after 1", err, calls)
			}
		})
	}
}

func TestRetryNeverRetriesAWrappedRefusal(t *testing.T) {
	t.Parallel()

	wrapped := errors.Join(errBoom, resilience.NewRefusal("breaker", resilience.ReasonCircuitOpen))
	calls := 0
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 5, Backoff: fixed(t, 0)},
		resilience.WithClock(newManual()))
	if err := p.Do(context.Background(), func(context.Context) error {
		calls++
		return wrapped
	}); err != wrapped || calls != 1 {
		t.Errorf("Do = %v after %d calls, want the wrapped refusal after 1", err, calls)
	}
}

func TestRetryNeverRunsThePredicateForASuccess(t *testing.T) {
	t.Parallel()

	ran := false
	p := mustRetry(t, resilience.RetryConfig{
		MaxAttempts: 3,
		Backoff:     fixed(t, 0),
		Predicate:   func(resilience.Attempt) bool { ran = true; return true },
	}, resilience.WithClock(newManual()))

	calls := 0
	if err := p.Do(resilience.WithRetryPredicate(context.Background(), func(resilience.Attempt) bool {
		ran = true
		return true
	}), func(context.Context) error {
		calls++
		return nil
	}); err != nil || calls != 1 || ran {
		t.Errorf("Do = %v after %d calls, predicate ran = %v, want nil after 1 and no predicate", err, calls, ran)
	}
}

func TestRetryDelayHookReplacesTheBackoffForOneAttempt(t *testing.T) {
	t.Parallel()

	manual := newManual()
	var rec recorder
	p := mustRetry(t, resilience.RetryConfig{
		MaxAttempts: 3,
		Backoff:     fixed(t, time.Hour),
		Delay: func(a resilience.Attempt) (time.Duration, bool) {
			if a.Number == 1 {
				return 3 * time.Second, true
			}
			return 0, false
		},
	}, resilience.WithClock(manual), resilience.WithListener(rec.listen))

	calls := 0
	result := goDo(context.Background(), p, func(context.Context) error {
		calls++
		if calls < 3 {
			return errBoom
		}
		return nil
	})
	waitPending(t, manual, 1)
	manual.Advance(3 * time.Second)
	waitPending(t, manual, 1)
	manual.Advance(time.Hour)
	if err := <-result; err != nil {
		t.Fatalf("Do = %v, want nil", err)
	}

	var delays []time.Duration
	for _, e := range rec.all() {
		if e.Kind == resilience.EventRetry {
			delays = append(delays, e.Delay)
		}
	}
	if want := []time.Duration{3 * time.Second, time.Hour}; !reflect.DeepEqual(delays, want) {
		t.Errorf("retry delays = %v, want %v", delays, want)
	}
}

func TestRetryDelayHookClampsANegativeDelay(t *testing.T) {
	t.Parallel()

	var rec recorder
	p := mustRetry(t, resilience.RetryConfig{
		MaxAttempts: 2,
		Backoff:     fixed(t, time.Hour),
		Delay:       func(resilience.Attempt) (time.Duration, bool) { return -time.Minute, true },
	}, resilience.WithClock(newManual()), resilience.WithListener(rec.listen))

	_ = p.Do(context.Background(), func(context.Context) error { return errBoom })
	for _, e := range rec.all() {
		if e.Kind == resilience.EventRetry && e.Delay != 0 {
			t.Errorf("retry delay = %v, want 0", e.Delay)
		}
	}
}

func TestRetryDelayHookRunsOnlyForAnAttemptToBeRetried(t *testing.T) {
	t.Parallel()

	var numbers []int
	p := mustRetry(t, resilience.RetryConfig{
		MaxAttempts: 2,
		Backoff:     fixed(t, 0),
		Delay: func(a resilience.Attempt) (time.Duration, bool) {
			numbers = append(numbers, a.Number)
			return 0, true
		},
	}, resilience.WithClock(newManual()))

	_ = p.Do(context.Background(), func(context.Context) error { return errBoom })
	if !reflect.DeepEqual(numbers, []int{1}) {
		t.Errorf("delay hook saw attempts %v, want [1]: the last attempt is not retried", numbers)
	}
}

func TestRetryContextEndedBeforeTheFirstAttempt(t *testing.T) {
	t.Parallel()

	manual := newManual()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, time.Second)},
		resilience.WithClock(manual))

	calls := 0
	err := p.Do(ctx, func(context.Context) error {
		calls++
		return nil
	})
	if err != context.Canceled || calls != 0 {
		t.Errorf("Do = %v after %d calls, want context.Canceled after 0", err, calls)
	}
	if got := manual.Pending(); got != 0 {
		t.Errorf("pending = %d, want 0", got)
	}
}

func TestRetryContextEndedAfterAFailedAttempt(t *testing.T) {
	t.Parallel()

	manual := newManual()
	ctx, cancel := context.WithCancel(context.Background())
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, time.Second)},
		resilience.WithClock(manual))

	calls := 0
	err := p.Do(ctx, func(context.Context) error {
		calls++
		cancel()
		return errBoom
	})
	if err != context.Canceled || calls != 1 {
		t.Errorf("Do = %v after %d calls, want context.Canceled after 1", err, calls)
	}
	if got := manual.Pending(); got != 0 {
		t.Errorf("pending = %d, want 0", got)
	}
}

func TestRetryContextEndedDuringTheWaitReturnsItsErrorNotItsCause(t *testing.T) {
	t.Parallel()

	manual := newManual()
	ctx, cancel := context.WithCancelCause(context.Background())
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, time.Hour)},
		resilience.WithClock(manual))

	calls := 0
	result := goDo(ctx, p, func(context.Context) error {
		calls++
		return errBoom
	})
	waitPending(t, manual, 1)
	cancel(errors.New("the cause"))

	if err := <-result; err != context.Canceled {
		t.Errorf("Do = %v, want ctx.Err() (context.Canceled), not the cause", err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
	waitPending(t, manual, 0)
}

func TestRetryDeadlineEndedDuringTheWait(t *testing.T) {
	t.Parallel()

	manual := newManual()
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, time.Hour)},
		resilience.WithClock(manual))

	result := goDo(ctx, p, func(context.Context) error { return errBoom })
	waitPending(t, manual, 1)
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Errorf("Do = %v, want the context's error", err)
	}
}

func TestRetryCallOverridePredicateChangesOneCallOnly(t *testing.T) {
	t.Parallel()

	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, 0)},
		resilience.WithClock(newManual()))

	var opSawOverride bool
	failing := func(ctx context.Context) error {
		opSawOverride = opSawOverride || resilience.CallOverridesVisible(ctx)
		return errBoom
	}

	calls := 0
	ctx := resilience.WithRetryPredicate(context.Background(), func(resilience.Attempt) bool { return false })
	if err := p.Do(ctx, func(c context.Context) error { calls++; return failing(c) }); err != errBoom || calls != 1 {
		t.Fatalf("overridden call: Do = %v after %d calls, want the error after 1", err, calls)
	}

	calls = 0
	if err := p.Do(context.Background(), func(c context.Context) error { calls++; return failing(c) }); err != errBoom || calls != 3 {
		t.Errorf("later call: Do = %v after %d calls, want the error after 3", err, calls)
	}
	if opSawOverride {
		t.Error("the operation's context carried a call override")
	}
}

func TestRetryCallOverridePredicateCanRetryWhatTheConfigDeclines(t *testing.T) {
	t.Parallel()

	p := mustRetry(t, resilience.RetryConfig{
		MaxAttempts: 3,
		Backoff:     fixed(t, 0),
		Predicate:   func(resilience.Attempt) bool { return false },
	}, resilience.WithClock(newManual()))

	calls := 0
	ctx := resilience.WithRetryPredicate(context.Background(), func(resilience.Attempt) bool { return true })
	_ = p.Do(ctx, func(context.Context) error { calls++; return errBoom })
	if calls != 3 {
		t.Errorf("calls = %d, want 3 under the overriding predicate", calls)
	}
}

func TestRetryCallOverrideDelayChangesOneCallOnly(t *testing.T) {
	t.Parallel()

	var rec recorder
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 2, Backoff: fixed(t, time.Minute)},
		resilience.WithClock(newManual()), resilience.WithListener(rec.listen))

	ctx := resilience.WithRetryDelay(context.Background(), func(resilience.Attempt) (time.Duration, bool) {
		return 0, true
	})
	_ = p.Do(ctx, func(context.Context) error { return errBoom })

	manual := newManual()
	p2 := mustRetry(t, resilience.RetryConfig{MaxAttempts: 2, Backoff: fixed(t, time.Minute)},
		resilience.WithClock(manual), resilience.WithListener(rec.listen))
	result := goDo(context.Background(), p2, func(context.Context) error { return errBoom })
	waitPending(t, manual, 1)
	manual.Advance(time.Minute)
	if err := <-result; err != errBoom {
		t.Fatalf("Do = %v, want the error", err)
	}

	var delays []time.Duration
	for _, e := range rec.all() {
		if e.Kind == resilience.EventRetry {
			delays = append(delays, e.Delay)
		}
	}
	if want := []time.Duration{0, time.Minute}; !reflect.DeepEqual(delays, want) {
		t.Errorf("retry delays = %v, want %v", delays, want)
	}
}

func TestRetryNilCallOverrideLeavesTheConfiguration(t *testing.T) {
	t.Parallel()

	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 2, Backoff: fixed(t, 0)},
		resilience.WithClock(newManual()))
	ctx := resilience.WithRetryPredicate(context.Background(), nil)
	ctx = resilience.WithRetryDelay(ctx, nil)

	calls := 0
	_ = p.Do(ctx, func(context.Context) error { calls++; return errBoom })
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}

func TestRetryInnerRetryDoesNotSeeTheOuterOverride(t *testing.T) {
	t.Parallel()

	newPolicy := func() resilience.Policy {
		return mustRetry(t, resilience.RetryConfig{MaxAttempts: 2, Backoff: fixed(t, 0)},
			resilience.WithClock(newManual()))
	}
	outer, inner := newPolicy(), newPolicy()

	innerCalls := 0
	ctx := resilience.WithRetryPredicate(context.Background(), func(resilience.Attempt) bool { return false })
	_ = outer.Do(ctx, func(c context.Context) error {
		return inner.Do(c, func(context.Context) error { innerCalls++; return errBoom })
	})
	if innerCalls != 2 {
		t.Errorf("inner calls = %d, want 2: the inner retry runs as configured", innerCalls)
	}
}

func TestRetryExecuteReturnsTheValueOfTheLastAttempt(t *testing.T) {
	t.Parallel()

	manual := newManual()
	p := mustRetry(t, resilience.RetryConfig{MaxAttempts: 3, Backoff: fixed(t, 0)},
		resilience.WithClock(manual))

	calls := 0
	v, err := resilience.Execute(context.Background(), p, func(context.Context) (int, error) {
		calls++
		if calls < 3 {
			return calls * 10, errBoom
		}
		return 99, nil
	})
	if v != 99 || err != nil {
		t.Errorf("Execute = %d, %v, want 99, nil", v, err)
	}

	calls = 0
	v, err = resilience.Execute(context.Background(), p, func(context.Context) (int, error) {
		calls++
		return calls * 10, errBoom
	})
	if v != 30 || err != errBoom {
		t.Errorf("exhausted Execute = %d, %v, want 30 and the error", v, err)
	}
}
