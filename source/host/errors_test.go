package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// netCancelled is a leaf that says it is a cancellation through its Is method, as the errors of the net
// package do.
type netCancelled struct{}

func (netCancelled) Error() string        { return "operation was canceled" }
func (netCancelled) Is(target error) bool { return target == context.Canceled }

// several joins its errors as they are, a nil and none at all included.
type several []error

func (s several) Error() string   { return "several" }
func (s several) Unwrap() []error { return s }

func TestAnOutcomeIsAStopOrTheEndOfAContextOnlyWhenEveryLeafIs(t *testing.T) {
	panicked := &PanicError{Member: "m", Value: ErrStop}
	cancelledPanic := &PanicError{Member: "m", Value: context.Canceled}
	tests := []struct {
		name            string
		err             error
		stop, cancelled bool
	}{
		{"nil", nil, false, false},
		{"other", errBoom, false, false},
		{"stop", ErrStop, true, false},
		{"wrapped stop", fmt.Errorf("a: %w", fmt.Errorf("b: %w", ErrStop)), true, false},
		{"stops joined", errors.Join(ErrStop, fmt.Errorf("a: %w", ErrStop)), true, false},
		{"stop joined with a failure", errors.Join(ErrStop, errBoom), false, false},
		{"failure joined with a stop", errors.Join(errBoom, ErrStop), false, false},
		{"stop and failure in one wrap", fmt.Errorf("%w: %w", errBoom, ErrStop), false, false},
		{"failure below a wrap", fmt.Errorf("a: %w", errors.Join(ErrStop, errors.Join(ErrStop, errBoom))), false, false},
		{"stop and cancellation", errors.Join(ErrStop, fmt.Errorf("a: %w", context.Canceled)), true, false},
		{"stop and deadline", errors.Join(ErrStop, context.DeadlineExceeded), false, false},
		{"cancellation", context.Canceled, false, true},
		{"deadline", context.DeadlineExceeded, false, true},
		{"cancellation and deadline", errors.Join(context.Canceled, context.DeadlineExceeded), false, true},
		{"cancellation of an Is method", fmt.Errorf("dial: %w", errors.Join(netCancelled{}, context.Canceled)), false, true},
		{"cancellation joined with a failure", errors.Join(context.Canceled, errBoom), false, false},
		{"nil joined", several{ErrStop, nil}, false, false},
		{"nothing joined", several{}, false, false},
		{"panic with a stop", panicked, false, false},
		{"stop joined with a panic", errors.Join(ErrStop, panicked), false, false},
		{"panic with a cancellation", fmt.Errorf("a: %w", cancelledPanic), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := outcome{err: tt.err}
			if got := o.isStop(); got != tt.stop {
				t.Errorf("isStop = %t, want %t", got, tt.stop)
			}
			if got := o.isContextEnd(); got != tt.cancelled {
				t.Errorf("isContextEnd = %t, want %t", got, tt.cancelled)
			}
		})
	}
}

// failures returns the members whose failure the Observer was told of.
func (o *observed) failures() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var members []string
	for _, e := range o.events {
		if e.Kind == EventMemberFailed {
			members = append(members, e.Member)
		}
	}
	return members
}

func TestAFailureJoinedWithAStopRequestIsReported(t *testing.T) {
	joined := errors.Join(errBoom, ErrStop)
	exits := func(f *fake) { f.exit(joined) }
	tests := []struct {
		name   string
		set    func(*fake)
		member func(*fake) Service
		then   func(*fake)
		failed []string
	}{
		{"exit of a service", nil, func(f *fake) Service { return f }, exits, []string{"f"}},
		{"exit of a task", nil, func(f *fake) Service { return fakeTask{f} }, exits, []string{"f"}},
		{"exit in a group", nil, func(f *fake) Service { return NewGroup("g", f) }, exits, []string{"f", "g"}},
		{
			"start", func(f *fake) { f.onStart = func(context.Context) error { return joined } },
			func(f *fake) Service { return f }, nil, []string{"f"},
		},
		{
			"start in a group", func(f *fake) { f.onStart = func(context.Context) error { return joined } },
			func(f *fake) Service { return NewGroup("g", f) }, nil, []string{"f", "g"},
		},
		{
			"stop", func(f *fake) { f.onStop = func(context.Context) error { return joined } },
			func(f *fake) Service { return f }, func(f *fake) { f.exit(ErrStop) }, []string{"f"},
		},
		{
			"stop in a group", func(f *fake) { f.onStop = func(context.Context) error { return joined } },
			func(f *fake) Service { return NewGroup("g", f) }, func(f *fake) { f.exit(ErrStop) }, []string{"f", "g"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				f, obs := b.fake("f"), &observed{}
				if tt.set != nil {
					tt.set(f)
				}
				b.run([]Option{WithObserver(obs)}, b.fake("a"), tt.member(f))
				if tt.then != nil {
					tt.then(f)
				}
				wantErrors(t, b.returned(), errBoom)
				equal(t, "failed members", obs.failures(), tt.failed)
				b.stoppedOnce()
			})
		})
	}
}

func TestAFailureJoinedWithTheCancellationOfTheStopIsReported(t *testing.T) {
	joined := func(ctx context.Context) error { return errors.Join(ctx.Err(), errBoom) }
	inGroup := func(s Service) Service { return NewGroup("g", s) }
	itself := func(s Service) Service { return s }
	tests := []struct {
		name   string
		start  func(context.Context) error
		member func(Service) Service
		failed []string
	}{
		{"exit", nil, itself, []string{"m"}},
		{"exit in a group", nil, inGroup, []string{"m", "g"}},
		{"start", func(ctx context.Context) error { <-ctx.Done(); return joined(ctx) }, itself, []string{"m"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				obs := &observed{}
				m := Service(NewTask("m", func(ctx context.Context) error { <-ctx.Done(); return joined(ctx) }))
				if tt.start != nil {
					f := b.fake("m")
					f.onStart = tt.start
					m = f
				}
				b.run([]Option{WithObserver(obs)}, b.fake("a"), tt.member(m))
				b.cancel()
				wantErrors(t, b.returned(), errBoom)
				equal(t, "failed members", obs.failures(), tt.failed)
			})
		})
	}
	t.Run("run that had not reported", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			b.run(nil, NewService("s", func(ctx context.Context, _ func(Status)) error { <-ctx.Done(); return joined(ctx) }))
			b.cancel()
			wantErrors(t, b.returned(), errBoom)
		})
	})
}

func TestAStopRequestJoinedWithACancellationIsACleanStop(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs := &observed{}
		task := NewTask("m", func(ctx context.Context) error { <-ctx.Done(); return errors.Join(ctx.Err(), ErrStop) })
		f := b.fake("f")
		b.run([]Option{WithObserver(obs)}, task, NewGroup("g", f))
		f.exit(errors.Join(ErrStop, context.Canceled))
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		equal(t, "failed members", obs.failures(), nil)
	})
}

func TestAStartTimeoutKeepsTheFailureJoinedWithIt(t *testing.T) {
	// The return of Start and the timeout come together, so the Host sees either first: both come up in
	// 50 rounds.
	for range 50 {
		inBubble(t, func(t *testing.T, b *bench) {
			f := b.fake("f")
			f.onStart = func(ctx context.Context) error {
				b.clock.Advance(defaultStartTimeout)
				return errors.Join(ctx.Err(), errBoom)
			}
			b.run(nil, f)
			wantErrors(t, b.returned(), ErrStartTimeout, errBoom)
		})
	}
}

func TestAStopThatHangsKeepsTheFailureOfTheStart(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		release := make(chan struct{})
		defer close(release)
		f := b.fake("f")
		f.onStart = func(ctx context.Context) error { <-ctx.Done(); return errors.Join(ctx.Err(), errBoom) }
		f.onStop = func(context.Context) error { <-release; return nil }
		b.run([]Option{WithGrace(time.Minute)}, f)
		b.cancel()
		b.stillRunning() // Start has returned by now
		b.clock.Advance(time.Minute)
		wantErrors(t, b.returned(), ErrStopTimeout, errBoom)
	})
}

func TestAStopTimeoutKeepsTheFailureJoinedWithIt(t *testing.T) {
	ctx := &spent{Context: t.Context()}
	hung := &fake{name: "hung", journal: &journal{}, done: make(chan struct{})}
	hung.onStop = func(context.Context) error {
		ctx.expired.Store(true)
		hung.exit(context.Canceled)
		return errors.Join(ctx.Err(), errBoom)
	}
	e := newEngine(newHost(t, nil).tree)
	batch, err := e.admit([]Service{hung})
	if err != nil {
		t.Fatalf("admit = %v", err)
	}
	batch[0].run()

	problems := e.stopMember(ctx, batch[0])
	if len(problems) != 1 || !slices.ContainsFunc(problems, func(err error) bool {
		return errors.Is(err, ErrStopTimeout) && errors.Is(err, errBoom)
	}) {
		t.Errorf("problems = %v, want one stop timeout holding %v", problems, errBoom)
	}
}
