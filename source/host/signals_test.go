package host

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// useSignals builds a Host that UseSignals was called on twice and returns where its signals come
// from.
func (b *bench) useSignals(opts ...Option) chan<- os.Signal {
	b.t.Helper()
	source := make(chan os.Signal)
	h := b.build(append(opts, WithSignalSource(source))...)
	UseSignals(h)
	UseSignals(h)
	return source
}

func TestTheFirstSignalStopsTheHost(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		signals := b.useSignals()
		task := b.fake("task")
		b.start(b.fake("a"), NewGroup("g", b.fake("b")), fakeTask{task})
		equal(t, "members", names(b.host.Members()), []string{"signals", "a", "g", "b", "task"})
		b.host.Add(b.fake("never"))
		signals <- os.Interrupt
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		equal(t, "starts", b.of("start"), []string{"a", "b", "task"})
		b.stoppedOnce()
	})
}

func TestASignalDuringStartStopsTheHost(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		signals := b.useSignals()
		slow := b.fake("slow")
		slow.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		b.start(slow, b.fake("never"))
		signals <- syscall.SIGTERM
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		equal(t, "starts", b.of("start"), []string{"slow"})
		b.stoppedOnce()
	})
}

func TestTheSecondSignalMakesRunReturnAtOnce(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		signals := b.useSignals()
		release := make(chan struct{})
		stubborn := b.fake("stubborn")
		stubborn.onStop = func(context.Context) error { <-release; stubborn.exit(nil); return nil }
		b.start(b.fake("a"), stubborn)
		signals <- os.Interrupt
		b.stillRunning()
		signals <- syscall.SIGTERM
		synctest.Wait()
		if err := b.returned(); err != ErrInterrupted {
			t.Errorf("Run = %v, want %v", err, ErrInterrupted)
		}
		equal(t, "stops", b.of("stop"), []string{"stubborn"})
		close(release)
		b.stoppedOnce()
	})
}

func TestSignalsKeepNothingRunning(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.useSignals()
		task := b.fake("task")
		b.start(fakeTask{task})
		b.stillRunning()
		task.exit(nil)
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	})
}

// readied closes itself at EventReady.
type readied chan struct{}

func (r readied) Observe(_ context.Context, e Event) {
	if e.Kind == EventReady {
		close(r)
	}
}

// terminateSelf sends SIGTERM to the process of the test, which must handle it.
func terminateSelf(t *testing.T) {
	t.Helper()
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := self.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

func skipWithoutSignals(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot send itself a signal on Windows")
	}
}

func TestASignalOfTheProcessStopsTheHost(t *testing.T) {
	skipWithoutSignals(t)
	ready := make(readied)
	h := newHost(t, []Option{WithObserver(ready)}, &fake{name: "a", journal: &journal{}, done: make(chan struct{})})
	UseSignals(h)
	result := make(chan error, 1)
	go func() { result <- h.Run(t.Context()) }()
	<-ready

	terminateSelf(t)
	select {
	case err := <-result:
		if err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still running after a signal")
	}
}

func TestTheCompanionTakesNoSignalOnceStopped(t *testing.T) {
	skipWithoutSignals(t)
	// Without a channel of the test's own, a signal nothing else takes ends the process.
	own := make(chan os.Signal, 1)
	signal.Notify(own, syscall.SIGTERM)
	defer signal.Stop(own)

	s := newSignals(newHost(t, nil))
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start = %v", err)
	}
	if err := s.Stop(t.Context()); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	terminateSelf(t)
	select {
	case <-own:
	case <-time.After(10 * time.Second):
		t.Fatal("the signal never arrived")
	}
	signal.Stop(own) // returns once the signal has been given to every channel registered for it
	if n := len(s.notified); n != 0 {
		t.Errorf("the stopped companion received %d signals, want none", n)
	}
}

func TestACompanionThatFailsToStartTakesNoSignal(t *testing.T) {
	skipWithoutSignals(t)
	// Without a channel of the test's own, a signal nothing else takes ends the process.
	own := make(chan os.Signal, 1)
	signal.Notify(own, syscall.SIGTERM)
	defer signal.Stop(own)

	s := newSignals(newHost(t, nil))
	if err := s.Stop(t.Context()); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	if err := s.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start = %v, want %v", err, context.Canceled)
	}
	terminateSelf(t)
	select {
	case <-own:
	case <-time.After(10 * time.Second):
		t.Fatal("the signal never arrived")
	}
	signal.Stop(own) // returns once the signal has been given to every channel registered for it
	if n := len(s.notified); n != 0 {
		t.Errorf("the companion that never started received %d signals, want none", n)
	}
}
