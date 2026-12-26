package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestMembersStartInOrderAndStopInReverse(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.run(nil,
			fakeOrdered{b.fake("last"), OrderLast}, b.fake("a"), fakeOrdered{b.fake("five"), 5},
			b.fake("b"), fakeOrdered{b.fake("zero"), 0}, fakeOrdered{b.fake("first"), OrderFirst},
		)
		equal(t, "starts", b.of("start"), []string{"first", "a", "b", "zero", "five", "last"})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		equal(t, "stops", b.of("stop"), []string{"last", "five", "zero", "b", "a", "first"})
	})
}

func TestAMemberStopsOnlyOnceTheOneAfterItHasExited(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		a, c := b.fake("a"), b.fake("c")
		c.onStop = func(context.Context) error { return nil }
		b.run(nil, a, c)
		b.cancel()
		b.stillRunning()
		equal(t, "stops while c runs", b.of("stop"), []string{"c"})
		c.exit(nil)
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestAStartFailureStopsWhatWasStarted(t *testing.T) {
	tests := []struct {
		name  string
		start func(context.Context) error
		want  string
	}{
		{"error", func(context.Context) error { return errBoom }, `host: "bad": boom`},
		{"panic", func(context.Context) error { panic(errBoom) }, `host: "bad" panicked: boom`},
		{"context error of its own", func(context.Context) error { return context.Canceled }, `host: "bad": context canceled`},
	}
	for _, tt := range tests {
		for _, policy := range []PanicPolicy{PanicFail, PanicIsolate} {
			t.Run(fmt.Sprintf("%s policy %d", tt.name, policy), func(t *testing.T) {
				inBubble(t, func(t *testing.T, b *bench) {
					bad := b.fake("bad")
					bad.onStart = tt.start
					b.run([]Option{WithPanicPolicy(policy)}, b.fake("a"), bad, b.fake("never"))
					wantMessage(t, b.returned(), tt.want)
					equal(t, "starts", b.of("start"), []string{"a", "bad"})
					b.stoppedOnce()
				})
			})
		}
	}
}

func TestInvalidMembersStartNothing(t *testing.T) {
	j := &journal{}
	named := func(name string) *fake { return &fake{name: name, journal: j, done: make(chan struct{})} }
	tests := []struct {
		name    string
		members []Service
		want    string
	}{
		{"nil", []Service{named("a"), nil}, "host: member 1 is nil"},
		{"blank name", []Service{named("a"), named(" \t")}, "host: member 1 has a blank name"},
		{"shared name", []Service{named("a"), named("a")}, `host: two members share the name "a"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				b.run(nil, tt.members...)
				wantMessage(t, b.returned(), tt.want)
				equal(t, "calls", j.all(), nil)
			})
		})
	}
}

func TestStartTimeoutNamesTheMemberStillStarting(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		hung := b.fake("hung")
		var cause error
		hung.onStart = func(ctx context.Context) error {
			<-ctx.Done()
			cause = context.Cause(ctx)
			return ctx.Err()
		}
		b.run([]Option{WithStartTimeout(time.Second)}, b.fake("a"), hung, b.fake("never"))
		b.clock.Advance(time.Second - 1)
		b.stillRunning()
		b.clock.Advance(1)
		err := b.returned()
		wantErrors(t, err, ErrStartTimeout)
		wantMessage(t, err, `host: "hung": host: start timed out`)
		wantMessage(t, cause, ErrStartTimeout.Error())
		b.stoppedOnce()
	})
}

func TestAStartThatIgnoresItsContextIsAbandonedWithTheGrace(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		release := make(chan struct{})
		hung := b.fake("hung")
		hung.onStart = func(context.Context) error { <-release; return nil }
		b.run(nil, b.fake("a"), hung)
		b.clock.Advance(defaultStartTimeout)
		b.stillRunning()
		b.clock.Advance(defaultGrace)
		wantErrors(t, b.returned(), ErrStartTimeout, ErrStopTimeout, ErrStopTimeout)
		b.stoppedOnce()
		close(release)
	})
}

func TestAStartThatReturnsWhileStoppingIsWaitedFor(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs, release := &observed{}, make(chan struct{})
		late := b.fake("late")
		late.onStart = func(context.Context) error { <-release; return nil }
		late.onStop = func(context.Context) error { return nil }
		b.run([]Option{WithObserver(obs)}, b.fake("a"), late)
		b.cancel()
		close(release)
		b.stillRunning()
		equal(t, "stops", b.of("stop"), []string{"late"})
		late.exit(errBoom)
		wantErrors(t, b.returned(), errBoom)
		equal(t, "events", obs.kinds(), []string{
			"member starting a", "member started a", "member starting late",
			"stopping",
			"member stopping late", "member started late", "member failed late",
			"member stopping a", "member stopped a",
		})
		b.stoppedOnce()
	})
}

func TestCancellingDuringStartIsNoFailure(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		slow := b.fake("slow")
		slow.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		b.run(nil, b.fake("a"), NewGroup("g", b.fake("b"), slow), b.fake("never"))
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		equal(t, "starts", b.of("start"), []string{"a", "b", "slow"})
		b.stoppedOnce()
	})
}

func TestAnExitDuringStartIsHandledAtOnce(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		a, slow := b.fake("a"), b.fake("slow")
		slow.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		b.run(nil, a, slow, b.fake("never"))
		a.exit(nil)
		wantErrors(t, b.returned(), ErrServiceExited)
		equal(t, "starts", b.of("start"), []string{"a", "slow"})
		b.stoppedOnce()
	})
}

func TestAnExitBeforeTheNextStartKeepsItFromBeingCalled(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		a, c := b.fake("a"), b.fake("c")
		c.onStart = func(context.Context) error { a.exit(errBoom); return nil }
		b.run(nil, a, c, b.fake("never"))
		wantErrors(t, b.returned(), errBoom)
		equal(t, "starts", b.of("start"), []string{"a", "c"})
		b.stoppedOnce()
	})
}

func TestATaskThatCompletesDuringStartDoesNotEndTheStart(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		task, next := b.fake("task"), b.fake("next")
		next.onStart = func(context.Context) error { task.exit(nil); return nil }
		b.run(nil, fakeTask{task}, next, b.fake("last"))
		b.stillRunning()
		equal(t, "starts", b.of("start"), []string{"task", "next", "last"})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestExitsOfAServiceAndATask(t *testing.T) {
	service := func(f *fake) Service { return f }
	task := func(f *fake) Service { return fakeTask{f} }
	companion := func(f *fake) Service { return fakeCompanion{f} }
	tests := []struct {
		name string
		role func(*fake) Service
		exit error
		want error // nil when the exit is success
	}{
		{"service returning nil", service, nil, ErrServiceExited},
		{"service returning an error", service, errBoom, errBoom},
		{"service returning a cancellation unasked", service, context.Canceled, context.Canceled},
		{"companion returning nil", companion, nil, ErrServiceExited},
		{"task returning nil", task, nil, nil},
		{"task returning an error", task, errBoom, errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				f := b.fake("it")
				b.run(nil, b.fake("a"), tt.role(f), b.fake("z"))
				f.exit(tt.exit)
				if tt.want == nil {
					b.stillRunning()
					b.cancel()
					if err := b.returned(); err != nil {
						t.Errorf("run = %v, want nil", err)
					}
				} else {
					wantErrors(t, b.returned(), tt.want)
				}
				b.stoppedOnce()
			})
		})
	}
}

func TestTheLastTaskToCompleteStopsTheCompanions(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		one, two := b.fake("one"), b.fake("two")
		b.run(nil, fakeCompanion{b.fake("c")}, fakeTask{one}, fakeTask{two})
		one.exit(nil)
		b.stillRunning()
		equal(t, "stops", b.of("stop"), nil)
		two.exit(nil)
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestTwoTasksCompletingTogetherEndTheRun(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		one, two := b.fake("one"), b.fake("two")
		b.run(nil, fakeTask{one}, fakeTask{two})
		go one.exit(nil)
		go two.exit(nil)
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestErrStopStopsEverythingWithoutAnError(t *testing.T) {
	asked := fmt.Errorf("updated: %w", ErrStop)
	t.Run("exit", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			f := b.fake("f")
			b.run(nil, b.fake("a"), NewGroup("outer", NewGroup("inner", f)), b.fake("z"))
			f.exit(asked)
			if err := b.returned(); err != nil {
				t.Errorf("run = %v, want nil", err)
			}
			b.stoppedOnce()
		})
	})
	t.Run("start", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			f := b.fake("f")
			f.onStart = func(context.Context) error { return asked }
			b.run(nil, b.fake("a"), NewGroup("g", f))
			if err := b.returned(); err != nil {
				t.Errorf("run = %v, want nil", err)
			}
			b.stoppedOnce()
		})
	})
	t.Run("stop problems are kept", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			a, f := b.fake("a"), b.fake("f")
			a.onStop = func(context.Context) error { a.exit(nil); return errBoom }
			b.run(nil, a, f)
			f.exit(asked)
			wantErrors(t, b.returned(), errBoom)
		})
	})
	t.Run("a panic is a panic", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			b.run(nil, NewService("f", func(context.Context) error { panic(ErrStop) }))
			var pe *PanicError
			if err := b.returned(); !errors.As(err, &pe) {
				t.Errorf("run = %v, want a *PanicError", err)
			}
		})
	})
}

func TestStopProblemsAreReportedAndTheRestIsStillStopped(t *testing.T) {
	tests := []struct {
		name string
		stop func(*fake) error
		want string
	}{
		{"stop error", func(f *fake) error { f.exit(nil); return errBoom }, `host: stop "bad": boom`},
		{"stop panic", func(f *fake) error { f.exit(nil); panic("oh no") }, `host: "bad" panicked: oh no`},
		{"exit error", func(f *fake) error { f.exit(errBoom); return nil }, `host: "bad": boom`},
		{"exit panic", func(f *fake) error { f.exit(&PanicError{Member: "bad", Value: 1}); return nil }, `host: "bad" panicked: 1`},
		{"both", func(f *fake) error { f.exit(errBoom); return errBoom }, "host: stop \"bad\": boom\nhost: \"bad\": boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				bad := b.fake("bad")
				bad.onStop = func(context.Context) error { return tt.stop(bad) }
				b.run([]Option{WithPanicPolicy(PanicIsolate)}, b.fake("a"), bad, b.fake("z"))
				b.cancel()
				wantMessage(t, b.returned(), tt.want)
				b.stoppedOnce()
			})
		})
	}
}

func TestStopTimeout(t *testing.T) {
	tests := []struct {
		name string
		stop func(ctx context.Context, release <-chan struct{}) error
	}{
		{"stop hangs", func(_ context.Context, release <-chan struct{}) error { <-release; return nil }},
		{"stop returns the end of its context", func(ctx context.Context, _ <-chan struct{}) error { <-ctx.Done(); return ctx.Err() }},
		{"stop returns but the member runs on", func(context.Context, <-chan struct{}) error { return nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				release := make(chan struct{})
				hung := b.fake("hung")
				hung.onStop = func(ctx context.Context) error { return tt.stop(ctx, release) }
				b.run([]Option{WithGrace(time.Minute)}, b.fake("a"), hung, b.fake("z"))
				b.cancel()
				b.clock.Advance(time.Minute - 1)
				b.stillRunning()
				equal(t, "stops within the grace", b.of("stop"), []string{"z", "hung"})
				b.clock.Advance(1)
				err := b.returned()
				wantErrors(t, err, ErrStopTimeout, ErrStopTimeout)
				if first := parts(err)[0].Error(); !strings.HasPrefix(first, `host: "hung": `) {
					t.Errorf("first error = %v, want it to name the member that hung", first)
				}
				b.stoppedOnce()
				close(release)
			})
		})
	}
}

func TestAStopProblemOfAMemberThatRunsOnComesWithAStopTimeout(t *testing.T) {
	const timedOut = `host: "bad": host: stop timed out`
	tests := []struct {
		name string
		stop func() error
		want string
	}{
		{"stop error", func() error { return errBoom }, `host: stop "bad": boom` + "\n" + timedOut},
		{"stop panic", func() error { panic("oh no") }, `host: "bad" panicked: oh no` + "\n" + timedOut},
		{"stop error that is a timeout", func() error { return ErrStopTimeout }, `host: stop "bad": host: stop timed out`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				bad := b.fake("bad")
				bad.onStop = func(context.Context) error { return tt.stop() }
				b.run(nil, bad)
				b.cancel()
				b.stillRunning()
				b.clock.Advance(defaultGrace)
				err := b.returned()
				if !errors.Is(err, ErrStopTimeout) {
					t.Errorf("run = %v, want %v", err, ErrStopTimeout)
				}
				wantMessage(t, err, tt.want)
				b.stoppedOnce()
			})
		})
	}
}

// spent is a context whose Err reports the deadline once expired is set, and whose Done never
// closes, so a wait under it takes what the member returns.
type spent struct {
	context.Context
	expired atomic.Bool
}

func (s *spent) Err() error {
	if s.expired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

func TestAStopThatReturnsTheEndOfItsContextIsAStopTimeout(t *testing.T) {
	ctx := &spent{Context: t.Context()}
	hung := &fake{name: "hung", journal: &journal{}, done: make(chan struct{})}
	hung.onStop = func(context.Context) error {
		ctx.expired.Store(true)
		hung.exit(context.Canceled)
		return context.DeadlineExceeded
	}
	e := newEngine(newHost(t, nil).tree)
	batch, err := e.admit([]Service{hung})
	if err != nil {
		t.Fatalf("admit = %v", err)
	}
	batch[0].run()

	problems := e.stopMember(ctx, batch[0])
	wantErrors(t, errors.Join(problems...), ErrStopTimeout)
	wantMessage(t, errors.Join(problems...), `host: "hung": host: stop timed out: context deadline exceeded`)
}

func TestReceiveTakesAValueThatIsReadyWhenTheWaitExpires(t *testing.T) {
	expired := make(chan struct{})
	close(expired)
	ch := make(chan int, 1)
	// The select picks between two ready channels at random, so both picks come up in 200 rounds.
	for range 200 {
		ch <- 1
		if v, ok := receive(ch, expired); !ok || v != 1 {
			t.Fatalf("receive = %d, %t, want 1, true", v, ok)
		}
	}
	if v, ok := receive(ch, expired); ok {
		t.Errorf("receive = %d, true from an empty channel, want false", v)
	}
}

func TestAMemberThatHadFinishedIsNoStopTimeoutOnceTheGraceIsSpent(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		release := make(chan struct{})
		task, hung := b.fake("task"), b.fake("hung")
		task.onStop = func(context.Context) error { return errBoom }
		hung.onStop = func(context.Context) error { <-release; return nil }
		b.run(nil, fakeTask{task}, hung)
		task.exit(nil)
		b.stillRunning()
		b.cancel()
		b.clock.Advance(defaultGrace)
		err := b.returned()
		wantErrors(t, err, ErrStopTimeout)
		wantMessage(t, err, `host: "hung": host: stop timed out`)
		b.stoppedOnce()
		close(release)
	})
}

func TestTheFailureComesBeforeIsolatedPanicsAndStopProblems(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		errStop, isolated := errors.New("stop"), errors.New("isolated")
		a, p, f := b.fake("a"), b.fake("p"), b.fake("f")
		a.onStop = func(context.Context) error { a.exit(nil); return errStop }
		b.run([]Option{WithPanicPolicy(PanicIsolate)}, a, p, f)
		p.exit(&PanicError{Member: "p", Value: isolated})
		b.stillRunning()
		f.exit(errBoom)
		wantErrors(t, b.returned(), errBoom, isolated, errStop)
		b.stoppedOnce()
	})
}

func TestPanicPolicies(t *testing.T) {
	// The panicking member is in a Group or not; the policy reaches both alike.
	for _, grouped := range []bool{false, true} {
		scene := func(b *bench, policy PanicPolicy) chan struct{} {
			fire := make(chan struct{})
			p := NewService("p", func(context.Context) error { <-fire; panic(errBoom) })
			if grouped {
				p = NewGroup("g", p, b.fake("sibling"))
			}
			b.run([]Option{WithPanicPolicy(policy)}, b.fake("a"), p)
			return fire
		}
		check := func(t *testing.T, err error) {
			t.Helper()
			wantErrors(t, err, errBoom)
			var pe *PanicError
			if !errors.As(err, &pe) || pe.Member != "p" || !strings.Contains(string(pe.Stack), "TestPanicPolicies") {
				t.Errorf("run = %v, want the *PanicError of p with its stack", err)
			}
		}
		t.Run(fmt.Sprintf("fail grouped=%v", grouped), func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				close(scene(b, PanicFail))
				check(t, b.returned())
				b.stoppedOnce()
			})
		})
		t.Run(fmt.Sprintf("isolate grouped=%v", grouped), func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				close(scene(b, PanicIsolate))
				b.stillRunning()
				equal(t, "stops", b.of("stop"), nil)
				b.cancel()
				check(t, b.returned())
				b.stoppedOnce()
			})
		})
	}
}

func TestAnIsolatedPanicOfTheLastMemberEndsTheRun(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.run([]Option{WithPanicPolicy(PanicIsolate)},
			fakeCompanion{b.fake("c")},
			NewGroup("g", NewService("p", func(context.Context) error { panic(errBoom) })))
		wantErrors(t, b.returned(), errBoom)
		b.stoppedOnce()
	})
}

type ctxKey struct{}

func TestTheContextsOfStartRunAndStop(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), ctxKey{}, "v"))
		defer cancel()
		var startCtx, runCtx, stopCtx context.Context
		f := b.fake("f")
		f.onStart = func(ctx context.Context) error { startCtx = ctx; return nil }
		f.onStop = func(ctx context.Context) error {
			stopCtx = ctx
			if err := ctx.Err(); err != nil {
				t.Errorf("stop context is done: %v", err)
			}
			f.exit(nil)
			return nil
		}
		work := NewService("work", func(ctx context.Context) error { runCtx = ctx; <-ctx.Done(); return ctx.Err() })

		h := newHost(t, []Option{WithClock(b.clock)}, f, work)
		go func() { b.result <- h.Run(ctx) }()
		synctest.Wait()
		if startCtx.Err() == nil {
			t.Error("start context is live after the start phase")
		}
		if d, ok := startCtx.Deadline(); !ok || !d.Equal(b.begun.Add(defaultStartTimeout)) {
			t.Errorf("start deadline = %v, %v", d, ok)
		}
		if err := runCtx.Err(); err != nil {
			t.Errorf("run context is done with the start phase: %v", err)
		}
		cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		if d, ok := stopCtx.Deadline(); !ok || !d.Equal(b.begun.Add(defaultGrace)) {
			t.Errorf("stop deadline = %v, %v", d, ok)
		}
		if err := stopCtx.Err(); err != context.Canceled {
			t.Errorf("stop context once Run returned = %v, want %v", err, context.Canceled)
		}
		for _, ctx := range []context.Context{startCtx, runCtx, stopCtx} {
			if ctx.Value(ctxKey{}) != "v" {
				t.Errorf("%v lacks the values of the run's context", ctx)
			}
		}
	})
}

func TestTheSystemClockBoundsStartAndStop(t *testing.T) {
	// The bubble's own time stands in for the system clock's and moves when everything is blocked.
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		hung := &fake{name: "hung", journal: &journal{}, done: make(chan struct{})}
		hung.onStart = func(context.Context) error { <-release; return nil }
		h := newHost(t, nil, hung)
		begun := time.Now()
		wantErrors(t, h.Run(t.Context()), ErrStartTimeout, ErrStopTimeout)
		if took := time.Since(begun); took != defaultStartTimeout+defaultGrace {
			t.Errorf("took %v, want the start timeout and the grace", took)
		}
		close(release)
	})
}

func TestAStartThatOutlastsTheDeadlineIsATimeoutEvenWhenItSucceeds(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		slow := b.fake("slow")
		slow.onStart = func(context.Context) error { b.clock.Advance(defaultStartTimeout); return nil }
		b.run(nil, b.fake("a"), slow)
		wantErrors(t, b.returned(), ErrStartTimeout)
		b.stoppedOnce()
	})
}

// on is an Observer that calls do at each event of kind that concerns member.
type on struct {
	kind   EventKind
	member string
	do     func()
}

func (o on) Observe(_ context.Context, e Event) {
	if e.Kind == o.kind && e.Member == o.member {
		o.do()
	}
}

func TestADeadlineThatPassesOnceAMemberHasStartedIsATimeout(t *testing.T) {
	tests := []struct {
		name, slow string // slow is the member whose EventMemberStarted outlasts the deadline
		want       string
		starts     []string
	}{
		{"between two members", "a", `host: "z": host: start timed out`, []string{"a"}},
		{"after the last", "z", `host: "z": host: start timed out`, []string{"a", "z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				obs := &observed{}
				outlast := on{EventMemberStarted, tt.slow, func() { b.clock.Advance(defaultStartTimeout) }}
				b.run([]Option{WithObserver(obs), WithObserver(outlast)}, b.fake("a"), b.fake("z"))
				wantMessage(t, b.returned(), tt.want)
				equal(t, "starts", b.of("start"), tt.starts)
				failures := slices.DeleteFunc(obs.kinds(), func(k string) bool { return !strings.HasPrefix(k, "member failed") })
				equal(t, "failures", failures, []string{"member failed z"})
				if n := obs.count(EventReady); n != 0 {
					t.Errorf("%d ready events, want none", n)
				}
				b.stoppedOnce()
			})
		})
	}
}

// A Start that returns the end of a context once the deadline has passed is the timeout of that
// member, not of the one after it. The Group is stopped beforehand to have its Start return one.
func TestAStartEndedByTheDeadlineIsTheTimeoutOfThatMember(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		g := NewGroup("g", b.fake("b"))
		if err := g.Stop(t.Context()); err != nil {
			t.Fatalf("Stop = %v", err)
		}
		outlast := on{EventMemberStarting, "g", func() { b.clock.Advance(defaultStartTimeout) }}
		b.run([]Option{WithObserver(outlast)}, b.fake("a"), g, b.fake("never"))
		wantMessage(t, b.returned(), `host: "g": host: start timed out`)
		equal(t, "starts", b.of("start"), []string{"a"})
		b.stoppedOnce()
	})
}

func TestAnEarlierDeadlineOfTheRunIsTheOneMembersSee(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		// The bubble's time is years behind the clock's.
		want := time.Now().Add(time.Hour)
		ctx, cancel := context.WithDeadline(t.Context(), want)
		defer cancel()
		var got time.Time
		var ok bool
		f := b.fake("f")
		f.onStart = func(ctx context.Context) error { got, ok = ctx.Deadline(); return ErrStop }
		if err := newHost(t, []Option{WithClock(b.clock)}, f).Run(ctx); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if !ok || !got.Equal(want) {
			t.Errorf("start deadline = %v, %v, want %v", got, ok, want)
		}
	})
}

func TestTheErrorOfAContextWithADeadlineOnAnotherClock(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		tests := []struct {
			name      string
			end       func(cancelParent, cancel func())
			err, want error // want is the cause
		}{
			{"elapsed", func(_, _ func()) { b.clock.Advance(time.Second) }, context.DeadlineExceeded, errBoom},
			{"cancelled", func(_, cancel func()) { cancel() }, context.Canceled, context.Canceled},
			{"parent cancelled", func(cancelParent, _ func()) { cancelParent() }, context.Canceled, context.Canceled},
		}
		for _, tt := range tests {
			parent, cancelParent := context.WithCancel(t.Context())
			ctx, cancel := withDeadline(b.clock, parent, time.Second, errBoom)
			if err := ctx.Err(); err != nil {
				t.Errorf("%s: Err before = %v, want nil", tt.name, err)
			}
			tt.end(cancelParent, cancel)
			<-ctx.Done()
			if err := ctx.Err(); err != tt.err {
				t.Errorf("%s: Err = %v, want %v", tt.name, err, tt.err)
			}
			if err := context.Cause(ctx); err != tt.want {
				t.Errorf("%s: Cause = %v, want %v", tt.name, err, tt.want)
			}
			cancel()
			cancelParent()
		}
	})
}

func TestAStartThatFailsWhileStoppingIsReported(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		late := b.fake("late")
		late.onStart = func(ctx context.Context) error { <-ctx.Done(); return errBoom }
		late.onStop = func(context.Context) error { return nil }
		b.run(nil, b.fake("a"), late)
		b.cancel()
		wantErrors(t, b.returned(), errBoom)
		b.stoppedOnce()
	})
}

// TestExitsRacingTheCancellation lets the scheduler interleave exits, a failure and the
// cancellation: whatever comes first, each member started is stopped once and the failure is
// reported.
func TestExitsRacingTheCancellation(t *testing.T) {
	for range 200 {
		begin := make(chan struct{})
		var failed atomic.Bool
		finish := func(context.Context) error { <-begin; return nil }
		fail := func(context.Context) error { <-begin; failed.Store(true); return errBoom }
		idle := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		counted := []*counting{
			{Task: NewTask("idle", idle)}, {Task: NewTask("bad", fail)}, {Task: NewTask("in", idle)},
			{Task: NewTask("one", finish)}, {Task: NewTask("two", finish)},
		}

		h := newHost(t, nil, counted[0], NewGroup("g", counted[1], counted[2]), counted[3], counted[4])
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() { result <- h.Run(ctx) }()
		go cancel()
		close(begin)
		err := <-result
		for _, c := range counted {
			if starts, stops := c.starts.Load(), c.stops.Load(); starts != stops || stops > 1 {
				t.Fatalf("%s was started %d times and stopped %d times", c.Name(), starts, stops)
			}
		}
		if errors.Is(err, errBoom) != failed.Load() || (err != nil && !failed.Load()) {
			t.Fatalf("run = %v, with a failure: %v", err, failed.Load())
		}
	}
}

// counting counts the Starts and Stops of a Task.
type counting struct {
	Task
	starts, stops atomic.Int32
}

func (c *counting) Start(ctx context.Context) error {
	c.starts.Add(1)
	return c.Task.Start(ctx)
}

func (c *counting) Stop(ctx context.Context) error {
	c.stops.Add(1)
	return c.Task.Stop(ctx)
}
