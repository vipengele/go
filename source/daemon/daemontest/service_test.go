package daemontest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
)

const (
	startTimeout = time.Minute
	grace        = 5 * time.Second
)

// run builds a Secondary Host over services on a fake clock and runs it in a goroutine. The returned
// channel receives Run's error.
func run(t *testing.T, ctx context.Context, clock *clocktest.Manual, services ...host.Service) <-chan error {
	t.Helper()
	h, err := host.New(host.Secondary(),
		host.WithClock(clock),
		host.WithStartTimeout(startTimeout),
		host.WithGrace(grace),
	)
	if err != nil {
		t.Fatal(err)
	}
	h.Add(services...)
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	return done
}

// result waits for Run's error.
func result(t *testing.T, ctx context.Context, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal("Run did not return")
		return nil
	}
}

func wait(t *testing.T, ctx context.Context, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("%s did not happen", what)
	}
}

func setup(t *testing.T) (context.Context, *clocktest.Manual) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx, clocktest.New(time.Unix(0, 0))
}

func TestFailStart(t *testing.T) {
	ctx, clock := setup(t)
	boom := errors.New("boom")
	s := NewService(t, "a", FailStart(boom))

	err := result(t, ctx, run(t, ctx, clock, s))
	if !errors.Is(err, boom) {
		t.Fatalf("Run = %v, want an error wrapping the start error", err)
	}
	if got, want := s.Calls(), []string{"start", "stop"}; !slices.Equal(got, want) {
		t.Errorf("Calls = %v, want %v", got, want)
	}
}

func TestHangStartTimesOut(t *testing.T) {
	ctx, clock := setup(t)
	s := NewService(t, "a", HangStart())
	done := run(t, ctx, clock, s)

	if err := awaitTimers(ctx, clock, 1); err != nil {
		t.Fatal(err)
	}
	clock.Advance(startTimeout)
	if err := result(t, ctx, done); !errors.Is(err, host.ErrStartTimeout) {
		t.Fatalf("Run = %v, want ErrStartTimeout", err)
	}
}

func TestReleaseStartsAHungStart(t *testing.T) {
	ctx, clock := setup(t)
	s := NewService(t, "a", HangStart())
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := run(t, runCtx, clock, s)

	if err := awaitTimers(ctx, clock, 1); err != nil {
		t.Fatal(err)
	}
	s.Release()
	wait(t, ctx, s.Started(), "start")
	cancel()
	if err := result(t, ctx, done); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if got, want := s.Calls(), []string{"start", "stop"}; !slices.Equal(got, want) {
		t.Errorf("Calls = %v, want %v", got, want)
	}
}

func TestIgnoreStopTimesOut(t *testing.T) {
	ctx, clock := setup(t)
	s := NewService(t, "a", IgnoreStop())
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := run(t, runCtx, clock, s)

	wait(t, ctx, s.Started(), "start")
	cancel()
	wait(t, ctx, s.Stopped(), "stop")
	if err := awaitTimers(ctx, clock, 1); err != nil {
		t.Fatal(err)
	}
	clock.Advance(grace)
	if err := result(t, ctx, done); !errors.Is(err, host.ErrStopTimeout) {
		t.Fatalf("Run = %v, want ErrStopTimeout", err)
	}
}

func TestReleaseFreesIgnoredStop(t *testing.T) {
	ctx, clock := setup(t)
	s := NewService(t, "a", IgnoreStop())
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := run(t, runCtx, clock, s)

	wait(t, ctx, s.Started(), "start")
	cancel()
	wait(t, ctx, s.Stopped(), "stop")
	s.Release()
	s.Release()
	if err := result(t, ctx, done); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	wait(t, ctx, s.Done(), "exit")
}

func TestFailRestartRequired(t *testing.T) {
	ctx, clock := setup(t)
	s := NewService(t, "a")
	done := run(t, ctx, clock, s)

	wait(t, ctx, s.Started(), "start")
	s.Fail(daemon.ErrRestartRequired)
	err := result(t, ctx, done)
	if !daemon.RestartRequested(err) {
		t.Fatalf("Run = %v, want a requested restart", err)
	}
	if !errors.Is(s.Err(), daemon.ErrRestartRequired) {
		t.Errorf("Err = %v, want ErrRestartRequired", s.Err())
	}
}

func TestFailEndsServiceWithErr(t *testing.T) {
	ctx, clock := setup(t)
	boom := errors.New("boom")
	s := NewService(t, "a")
	done := run(t, ctx, clock, s)

	wait(t, ctx, s.Started(), "start")
	s.Fail(boom)
	s.Fail(errors.New("later"))
	if err := result(t, ctx, done); !errors.Is(err, boom) {
		t.Fatalf("Run = %v, want an error wrapping the failure", err)
	}
	if !errors.Is(s.Err(), boom) {
		t.Errorf("Err = %v, want the first failure", s.Err())
	}
}

func TestStopErr(t *testing.T) {
	ctx, clock := setup(t)
	boom := errors.New("boom")
	s := NewService(t, "a", StopErr(boom))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := run(t, runCtx, clock, s)

	wait(t, ctx, s.Started(), "start")
	cancel()
	if err := result(t, ctx, done); !errors.Is(err, boom) {
		t.Fatalf("Run = %v, want an error wrapping the stop error", err)
	}
}

func TestCleanStop(t *testing.T) {
	ctx, clock := setup(t)
	s := NewService(t, "a")
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := run(t, runCtx, clock, s)

	wait(t, ctx, s.Started(), "start")
	cancel()
	if err := result(t, ctx, done); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if got, want := s.Calls(), []string{"start", "stop"}; !slices.Equal(got, want) {
		t.Errorf("Calls = %v, want %v", got, want)
	}
}

func TestOrderSortsServices(t *testing.T) {
	ctx, clock := setup(t)
	boom := errors.New("boom")
	late := NewService(t, "late", Order(2))
	mid := NewService(t, "mid")
	early := NewService(t, "early", Order(-1), FailStart(boom))

	// The failing Service is given last yet starts first, so no other Start is called.
	err := result(t, ctx, run(t, ctx, clock, late, mid, early))
	if !errors.Is(err, boom) {
		t.Fatalf("Run = %v, want an error wrapping the start error", err)
	}
	if got := early.Calls(); !slices.Equal(got, []string{"start", "stop"}) {
		t.Errorf("early Calls = %v, want start and stop", got)
	}
	for _, s := range []*Service{mid, late} {
		if got := s.Calls(); len(got) != 0 {
			t.Errorf("%s Calls = %v, want none", s.Name(), got)
		}
	}
}

func TestNewServiceIsAHelper(t *testing.T) {
	tb := newRecordingTB(t)
	NewService(tb, "a")
	if tb.helpers != 1 {
		t.Fatalf("Helper called %d times, want 1", tb.helpers)
	}
}

func TestNewServiceCleanupReleasesAHungStart(t *testing.T) {
	ctx, _ := setup(t)
	tb := newRecordingTB(t)
	s := NewService(tb, "a", HangStart())

	started := make(chan error, 1)
	go func() { started <- s.Start(context.Background()) }()
	tb.runCleanups()

	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("Start = %v, want nil", err)
		}
	case <-ctx.Done():
		t.Fatal("Start still hangs after the test's cleanup")
	}
}
