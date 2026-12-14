package resilience_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/resilience"
)

func newManual() *clocktest.Manual {
	return clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
}

// startDo runs p.Do with op in its own goroutine and returns once op has started, along with a
// channel carrying Do's error. op is the operation itself; started is closed before it runs.
func startDo(
	t *testing.T, ctx context.Context, p resilience.Policy, op func(context.Context) error,
) <-chan error {
	t.Helper()

	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- p.Do(ctx, func(ctx context.Context) error {
			close(started)
			return op(ctx)
		})
	}()
	<-started
	return result
}

func mustTimeout(t *testing.T, d time.Duration, opts ...resilience.Option) resilience.Policy {
	t.Helper()

	p, err := resilience.NewTimeout("timeout", d, opts...)
	if err != nil {
		t.Fatalf("NewTimeout: %v", err)
	}
	return p
}

func wantTimeoutRefusal(t *testing.T, err error) *resilience.RefusalError {
	t.Helper()

	var re *resilience.RefusalError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *RefusalError", err)
	}
	if re.Policy != "timeout" || re.Reason != resilience.ReasonTimeout {
		t.Errorf("refusal = %+v, want policy timeout, reason %q", re, resilience.ReasonTimeout)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("errors.Is(%v, context.DeadlineExceeded) = false, want true", err)
	}
	return re
}

func TestNewTimeoutRejectsInvalidOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		policy     string
		duration   time.Duration
		opts       []resilience.Option
		wantOption string
	}{
		{"empty name", "", time.Second, nil, "name"},
		{"zero duration", "timeout", 0, nil, "duration"},
		{"negative duration", "timeout", -time.Second, nil, "duration"},
		{"nil clock", "timeout", time.Second, []resilience.Option{resilience.WithClock(nil)}, "WithClock"},
		{"nil listener", "timeout", time.Second, []resilience.Option{resilience.WithListener(nil)}, "WithListener"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p, err := resilience.NewTimeout(tt.policy, tt.duration, tt.opts...)
			var ce *resilience.ConfigError
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v, want a *ConfigError", err)
			}
			if ce.Policy != tt.policy || ce.Option != tt.wantOption {
				t.Errorf("config error = %+v, want policy %q, option %s", ce, tt.policy, tt.wantOption)
			}
			if p != nil {
				t.Errorf("policy = %v, want nil alongside an error", p)
			}
		})
	}
}

func TestTimeoutName(t *testing.T) {
	t.Parallel()

	if got := mustTimeout(t, time.Second).Name(); got != "timeout" {
		t.Errorf("Name() = %q, want timeout", got)
	}
}

func TestTimeoutRefusesACallWhoseDeadlinePasses(t *testing.T) {
	t.Parallel()

	manual := newManual()
	p := mustTimeout(t, time.Second, resilience.WithClock(manual))

	var opCtx context.Context
	result := startDo(t, context.Background(), p, func(ctx context.Context) error {
		opCtx = ctx
		<-ctx.Done()
		return ctx.Err()
	})

	if got := manual.Pending(); got != 1 {
		t.Fatalf("pending = %d while op runs, want 1", got)
	}
	manual.Advance(time.Second)
	err := <-result

	re := wantTimeoutRefusal(t, err)
	if cause := context.Cause(opCtx); cause != error(re) {
		t.Errorf("context.Cause(op context) = %v, want the returned refusal", cause)
	}
	if got := manual.Pending(); got != 0 {
		t.Errorf("pending = %d after Do, want 0", got)
	}
}

func TestTimeoutRefusesWhenOpReturnsNilAfterTheDeadline(t *testing.T) {
	t.Parallel()

	manual := newManual()
	p := mustTimeout(t, time.Second, resilience.WithClock(manual))

	result := startDo(t, context.Background(), p, func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	})
	manual.Advance(time.Second)

	_ = wantTimeoutRefusal(t, <-result)
}

func TestTimeoutDoesNotFireBeforeTheDuration(t *testing.T) {
	t.Parallel()

	manual := newManual()
	p := mustTimeout(t, time.Second, resilience.WithClock(manual))

	finish := make(chan struct{})
	result := startDo(t, context.Background(), p, func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-finish:
			return nil
		}
	})
	manual.Advance(time.Second - time.Nanosecond)
	close(finish)

	if err := <-result; err != nil {
		t.Errorf("err = %v, want nil", err)
	}
	if got := manual.Pending(); got != 0 {
		t.Errorf("pending = %d after Do, want 0", got)
	}
}

func TestTimeoutPassesTheOperationsOutcomeThrough(t *testing.T) {
	t.Parallel()

	errOp := errors.New("op failed")

	tests := []struct {
		name string
		err  error
	}{
		{"success", nil},
		{"op error", errOp},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			manual := newManual()
			p := mustTimeout(t, time.Second, resilience.WithClock(manual))

			var opCtx context.Context
			err := p.Do(context.Background(), func(ctx context.Context) error {
				opCtx = ctx
				return tt.err
			})
			if err != tt.err {
				t.Errorf("err = %v, want %v unchanged", err, tt.err)
			}
			if got := manual.Pending(); got != 0 {
				t.Errorf("pending = %d after Do, want 0", got)
			}
			if cause := context.Cause(opCtx); !errors.Is(cause, context.Canceled) {
				t.Errorf("context.Cause(op context) = %v after Do, want context.Canceled", cause)
			}
		})
	}
}

func TestTimeoutReturnsTheCallersCancellationAsItsOwn(t *testing.T) {
	t.Parallel()

	manual := newManual()
	p := mustTimeout(t, time.Second, resilience.WithClock(manual))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := p.Do(ctx, func(opCtx context.Context) error {
		cancel()
		<-opCtx.Done()
		return opCtx.Err()
	})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	var re *resilience.RefusalError
	if errors.As(err, &re) {
		t.Errorf("err = %v, want no *RefusalError", err)
	}
	if got := manual.Pending(); got != 0 {
		t.Errorf("pending = %d after Do, want 0", got)
	}
}

func TestTimeoutReturnsTheCallersDeadlineAsItsOwn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		opts []resilience.Option
	}{
		{"system clock", nil},
		{"manual clock", []resilience.Option{resilience.WithClock(newManual())}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := mustTimeout(t, time.Hour, tt.opts...)
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()

			var opCtx context.Context
			err := p.Do(ctx, func(ctx context.Context) error {
				opCtx = ctx
				<-ctx.Done()
				return ctx.Err()
			})

			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want context.DeadlineExceeded", err)
			}
			var re *resilience.RefusalError
			if errors.As(err, &re) {
				t.Errorf("err = %v, want no *RefusalError", err)
			}
			if errors.As(context.Cause(opCtx), &re) {
				t.Errorf("context.Cause(op context) = %v, want the caller's cause", context.Cause(opCtx))
			}
		})
	}
}

func TestTimeoutOnTheSystemClockRefusesACallWhoseDeadlinePasses(t *testing.T) {
	t.Parallel()

	p := mustTimeout(t, time.Millisecond)

	var opCtx context.Context
	err := p.Do(context.Background(), func(ctx context.Context) error {
		opCtx = ctx
		<-ctx.Done()
		return ctx.Err()
	})

	re := wantTimeoutRefusal(t, err)
	if cause := context.Cause(opCtx); cause != error(re) {
		t.Errorf("context.Cause(op context) = %v, want the returned refusal", cause)
	}
}

func TestTimeoutOnTheSystemClockPassesTheOperationsErrorThrough(t *testing.T) {
	t.Parallel()

	errOp := errors.New("op failed")
	p := mustTimeout(t, time.Hour)

	var opCtx context.Context
	err := p.Do(context.Background(), func(ctx context.Context) error {
		opCtx = ctx
		return errOp
	})
	if err != errOp {
		t.Errorf("err = %v, want %v unchanged", err, errOp)
	}
	if opCtx.Err() == nil {
		t.Error("op context still live after Do, want it ended")
	}
}

func TestTimeoutEmitsEventsInOrder(t *testing.T) {
	t.Parallel()

	errOp := errors.New("op failed")
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("in time", func(t *testing.T) {
		t.Parallel()

		manual := clocktest.New(start)
		var events []resilience.Event
		p := mustTimeout(t, time.Second, resilience.WithClock(manual),
			resilience.WithListener(func(e resilience.Event) { events = append(events, e) }))

		finish := make(chan struct{})
		result := startDo(t, context.Background(), p, func(context.Context) error {
			<-finish
			return errOp
		})
		manual.Advance(500 * time.Millisecond)
		close(finish)
		if err := <-result; err != errOp {
			t.Fatalf("err = %v, want %v", err, errOp)
		}

		want := []resilience.Event{
			{Policy: "timeout", Kind: resilience.EventAttemptStarted, Attempt: resilience.Attempt{Number: 1}, Time: start},
			{
				Policy: "timeout", Kind: resilience.EventAttemptFinished,
				Attempt: resilience.Attempt{Number: 1, Err: errOp, Duration: 500 * time.Millisecond},
				Err:     errOp, Time: start.Add(500 * time.Millisecond),
			},
		}
		compareEvents(t, events, want)
	})

	t.Run("timeout", func(t *testing.T) {
		t.Parallel()

		manual := clocktest.New(start)
		var events []resilience.Event
		p := mustTimeout(t, time.Second, resilience.WithClock(manual),
			resilience.WithListener(func(e resilience.Event) { events = append(events, e) }))

		result := startDo(t, context.Background(), p, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
		manual.Advance(time.Second)
		err := <-result
		re := wantTimeoutRefusal(t, err)

		end := start.Add(time.Second)
		attempt := resilience.Attempt{Number: 1, Err: context.Canceled, Duration: time.Second}
		want := []resilience.Event{
			{Policy: "timeout", Kind: resilience.EventAttemptStarted, Attempt: resilience.Attempt{Number: 1}, Time: start},
			{Policy: "timeout", Kind: resilience.EventAttemptFinished, Attempt: attempt, Err: context.Canceled, Time: end},
			{Policy: "timeout", Kind: resilience.EventTimeout, Attempt: attempt, Err: re, Time: end},
			{Policy: "timeout", Kind: resilience.EventRefused, Attempt: attempt, Err: re, Time: end},
		}
		compareEvents(t, events, want)
	})
}

func compareEvents(t *testing.T, got, want []resilience.Event) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("got %d events %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestExecuteThroughATimeoutReturnsTheValue(t *testing.T) {
	t.Parallel()

	p := mustTimeout(t, time.Second, resilience.WithClock(newManual()))
	got, err := resilience.Execute(context.Background(), p, func(context.Context) (string, error) {
		return "value", nil
	})
	if err != nil || got != "value" {
		t.Errorf("Execute = %q, %v, want value, nil", got, err)
	}
}

func TestTimeoutStopsTheDeadlineAsSoonAsTheOperationReturns(t *testing.T) {
	clk := newManual()
	var pendingAtFinish = -1
	listener := func(e resilience.Event) {
		if e.Kind != resilience.EventAttemptFinished {
			return
		}
		pendingAtFinish = clk.Pending()
		// A deadline still pending when the operation has returned would fire here and turn the
		// finished call into a refusal.
		clk.Advance(time.Hour)
	}
	p := mustTimeout(t, time.Minute, resilience.WithClock(clk), resilience.WithListener(listener))

	err := p.Do(context.Background(), func(context.Context) error { return nil })

	if err != nil {
		t.Errorf("Do = %v, want nil: the operation returned before the deadline", err)
	}
	if pendingAtFinish != 0 {
		t.Errorf("Pending() when the attempt finished = %d, want 0", pendingAtFinish)
	}
}

func mustDeadliner(t *testing.T, p resilience.Policy) resilience.Deadliner {
	t.Helper()

	d, ok := p.(resilience.Deadliner)
	if !ok {
		t.Fatalf("%T does not implement Deadliner", p)
	}
	return d
}

func TestDeadlineEndsTheContextOnTheClockAndNotBefore(t *testing.T) {
	t.Parallel()

	manual := newManual()
	d := mustDeadliner(t, mustTimeout(t, time.Second, resilience.WithClock(manual)))

	opCtx, done := d.Deadline(context.Background())
	if got := manual.Pending(); got != 1 {
		t.Fatalf("pending = %d after Deadline, want 1", got)
	}
	manual.Advance(time.Second - time.Nanosecond)
	if cause := context.Cause(opCtx); cause != nil {
		t.Fatalf("context.Cause(op context) = %v before the deadline, want nil", cause)
	}

	manual.Advance(time.Nanosecond)
	re := wantTimeoutRefusal(t, context.Cause(opCtx))

	if err := done(context.Canceled); err != error(re) {
		t.Errorf("done = %v, want the refusal that is the context's cause", err)
	}
	if err := done(nil); err != nil {
		t.Errorf("second done = %v, want nil", err)
	}
	if cause := context.Cause(opCtx); cause != error(re) {
		t.Errorf("context.Cause(op context) = %v after done, want the refusal", cause)
	}
}

func TestDeadlineDoneBeforeTheDeadlineStopsIt(t *testing.T) {
	t.Parallel()

	manual := newManual()
	events := &recorder{}
	d := mustDeadliner(t, mustTimeout(t, time.Second,
		resilience.WithClock(manual), resilience.WithListener(events.listen)))

	opCtx, done := d.Deadline(context.Background())
	manual.Advance(500 * time.Millisecond)
	if err := done(nil); err != nil {
		t.Errorf("done = %v, want nil", err)
	}
	if got := manual.Pending(); got != 0 {
		t.Errorf("pending = %d after done, want 0", got)
	}
	if cause := context.Cause(opCtx); cause != context.Canceled {
		t.Errorf("context.Cause(op context) = %v after done, want context.Canceled", cause)
	}

	manual.Advance(time.Hour)
	if err := done(nil); err != nil {
		t.Errorf("second done = %v, want nil", err)
	}
	if got := len(events.all()); got != 2 {
		t.Errorf("got %d events, want 2: the second done emits none", got)
	}
}

func TestDeadlineEmitsTheEventsOfDo(t *testing.T) {
	t.Parallel()

	errOp := errors.New("op failed")
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		advance time.Duration
		err     error
	}{
		{"in time", 500 * time.Millisecond, errOp},
		{"timeout", time.Second, context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doClock, doEvents := clocktest.New(start), &recorder{}
			p := mustTimeout(t, time.Second, resilience.WithClock(doClock), resilience.WithListener(doEvents.listen))
			result := startDo(t, context.Background(), p, func(ctx context.Context) error {
				if tt.err == context.Canceled {
					<-ctx.Done()
				} else {
					for doClock.Now().Sub(start) < tt.advance {
						runtime.Gosched()
					}
				}
				return tt.err
			})
			doClock.Advance(tt.advance)
			doErr := <-result

			dlClock, dlEvents := clocktest.New(start), &recorder{}
			d := mustDeadliner(t, mustTimeout(t, time.Second,
				resilience.WithClock(dlClock), resilience.WithListener(dlEvents.listen)))
			_, done := d.Deadline(context.Background())
			dlClock.Advance(tt.advance)
			dlErr := done(tt.err)

			if tt.err == context.Canceled {
				_ = wantTimeoutRefusal(t, dlErr)
				_ = wantTimeoutRefusal(t, doErr)
			} else if dlErr != nil || doErr != errOp {
				t.Errorf("done = %v, Do = %v, want nil and the operation's error", dlErr, doErr)
			}

			// Each call creates its own refusal, so Do's events carry Deadline's in their place.
			want := doEvents.all()
			for i := range want {
				if want[i].Err == doErr && doErr != errOp {
					want[i].Err = dlErr
				}
			}
			compareEvents(t, dlEvents.all(), want)
		})
	}
}
