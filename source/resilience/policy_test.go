package resilience_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/resilience"
)

// fakePolicy runs op calls times, or refuses before running it when refuse is set, and returns
// the error of the last call, or the refusal.
type fakePolicy struct {
	calls  int
	refuse bool
}

func (p fakePolicy) Name() string { return "fake" }

func (p fakePolicy) Do(ctx context.Context, op func(context.Context) error) error {
	if p.refuse {
		return resilience.NewRefusal(p.Name(), resilience.ReasonBulkheadFull)
	}
	var err error
	for range p.calls {
		err = op(ctx)
	}
	return err
}

func TestExecuteReturnsTheLastValueAndTheErrorOfDo(t *testing.T) {
	t.Parallel()

	errOp := errors.New("op failed")

	tests := []struct {
		name      string
		policy    fakePolicy
		results   []error
		wantValue int
		wantErr   error
	}{
		{"success", fakePolicy{calls: 1}, []error{nil}, 1, nil},
		{"op error passes through with its value", fakePolicy{calls: 1}, []error{errOp}, 1, errOp},
		{"several calls keep the last value", fakePolicy{calls: 3}, []error{errOp, errOp, nil}, 3, nil},
		{"op never runs", fakePolicy{calls: 0}, nil, 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			n := 0
			got, err := resilience.Execute(context.Background(), tt.policy, func(context.Context) (int, error) {
				err := tt.results[n]
				n++
				return n, err
			})
			if got != tt.wantValue {
				t.Errorf("value = %d, want %d", got, tt.wantValue)
			}
			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestExecuteOnARefusalReturnsTheZeroValue(t *testing.T) {
	t.Parallel()

	ran := false
	got, err := resilience.Execute(context.Background(), fakePolicy{refuse: true},
		func(context.Context) (string, error) {
			ran = true
			return "value", nil
		})

	if ran {
		t.Error("op ran, want it refused")
	}
	if got != "" {
		t.Errorf("value = %q, want the zero value", got)
	}
	var re *resilience.RefusalError
	if !errors.As(err, &re) || re.Reason != resilience.ReasonBulkheadFull {
		t.Errorf("err = %v, want a bulkhead refusal", err)
	}
}

// abandoningPolicy returns a refusal while op is still running, and lets op finish afterwards.
type abandoningPolicy struct {
	release chan struct{}
	done    chan struct{}
}

func (abandoningPolicy) Name() string { return "abandoning" }

func (p abandoningPolicy) Do(ctx context.Context, op func(context.Context) error) error {
	go func() {
		defer close(p.done)
		<-p.release
		_ = op(ctx)
	}()
	return resilience.NewRefusal(p.Name(), resilience.ReasonTimeout)
}

func TestExecuteIgnoresAValueProducedAfterDoReturns(t *testing.T) {
	t.Parallel()

	p := abandoningPolicy{release: make(chan struct{}), done: make(chan struct{})}
	got, err := resilience.Execute(context.Background(), p, func(context.Context) (int, error) {
		return 42, nil
	})
	close(p.release)
	<-p.done

	if got != 0 {
		t.Errorf("value = %d, want 0", got)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want a timeout refusal", err)
	}
}

func TestNotifyCallsEveryListenerInOrder(t *testing.T) {
	t.Parallel()

	e := resilience.Event{Policy: "p", Kind: resilience.EventTimeout}

	tests := []struct {
		name      string
		listeners int
	}{
		{"none", 0},
		{"one", 1},
		{"several", 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var order []int
			var listeners []resilience.Listener
			for i := range tt.listeners {
				listeners = append(listeners, func(got resilience.Event) {
					if got != e {
						t.Errorf("listener %d got %+v, want %+v", i, got, e)
					}
					order = append(order, i)
				})
			}
			resilience.Notify(listeners, e)

			if len(order) != tt.listeners {
				t.Fatalf("called %d listeners, want %d", len(order), tt.listeners)
			}
			for i, got := range order {
				if got != i {
					t.Errorf("call %d went to listener %d", i, got)
				}
			}
		})
	}
}

func TestNotifyIsNilSafe(t *testing.T) {
	t.Parallel()

	resilience.Notify(nil, resilience.Event{})
	resilience.Notify([]resilience.Listener{nil}, resilience.Event{})
	resilience.Options{}.Notify(resilience.Event{})
}

func TestNewOptions(t *testing.T) {
	t.Parallel()

	manual := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

	tests := []struct {
		name       string
		opts       []resilience.Option
		wantOption string
	}{
		{"defaults", nil, ""},
		{"manual clock", []resilience.Option{resilience.WithClock(manual)}, ""},
		{"nil clock", []resilience.Option{resilience.WithClock(nil)}, "WithClock"},
		{"nil listener", []resilience.Option{resilience.WithListener(nil)}, "WithListener"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o, err := resilience.NewOptions("p", tt.opts...)
			if tt.wantOption == "" {
				if err != nil {
					t.Fatalf("NewOptions: %v", err)
				}
				return
			}
			var ce *resilience.ConfigError
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v, want a *ConfigError", err)
			}
			if ce.Policy != "p" || ce.Option != tt.wantOption {
				t.Errorf("config error = %+v, want policy p, option %s", ce, tt.wantOption)
			}
			if o.Clock != nil || o.Listeners != nil {
				t.Errorf("options = %+v, want the zero Options alongside an error", o)
			}
		})
	}
}

func TestNewOptionsDefaultsToTheSystemClock(t *testing.T) {
	t.Parallel()

	o, err := resilience.NewOptions("p")
	if err != nil {
		t.Fatalf("NewOptions: %v", err)
	}
	if !clock.IsSystem(o.Clock) {
		t.Errorf("clock = %T, want the system clock", o.Clock)
	}
	if len(o.Listeners) != 0 {
		t.Errorf("listeners = %d, want none", len(o.Listeners))
	}
}

func TestNewOptionsKeepsTheClockAndListenersInOrder(t *testing.T) {
	t.Parallel()

	manual := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	var order []string
	o, err := resilience.NewOptions("p",
		resilience.WithClock(manual),
		resilience.WithListener(func(resilience.Event) { order = append(order, "first") }),
		resilience.WithListener(func(resilience.Event) { order = append(order, "second") }),
	)
	if err != nil {
		t.Fatalf("NewOptions: %v", err)
	}
	if o.Clock != clock.Clock(manual) {
		t.Errorf("clock = %v, want the manual clock", o.Clock)
	}

	o.Notify(resilience.Event{Policy: "p", Kind: resilience.EventAttemptStarted, Time: o.Clock.Now()})
	if len(order) != 2 || order[0] != "first" || order[1] != "second" {
		t.Errorf("listener order = %v, want [first second]", order)
	}
}
