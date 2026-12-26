package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/clock/clocktest"
)

// count returns how many of the events seen are of kind.
func (o *observed) count(kind EventKind) int {
	n := 0
	for _, k := range o.kinds() {
		if k == string(kind) {
			n++
		}
	}
	return n
}

// names returns the names of members, in order.
func names(members []Service) []string {
	var all []string
	for _, s := range members {
		all = append(all, s.Name())
	}
	return all
}

func TestNewReturnsTheErrorOfAnOption(t *testing.T) {
	if h, err := New(WithGrace(0)); err == nil || h != nil {
		t.Errorf("New = %v, %v, want an error alone", h, err)
	}
}

func TestConfigureStepsRunInOrderBeforeAnythingStarts(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		h := b.build()
		step := func(name string) func(*Host) error {
			return func(given *Host) error {
				b.add("step " + name)
				given.Add(b.fake(name))
				return nil
			}
		}
		h.Configure(step("one"))
		h.Configure(func(h *Host) error { h.Configure(step("nested")); return nil })
		h.Configure(step("two"))
		b.start(b.fake("a"))
		equal(t, "calls", b.all(), []string{
			"step one", "step two", "step nested", "start a", "start one", "start two", "start nested",
		})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestAFailedConfigureStepStartsNothing(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs := &observed{}
		h := b.build(WithObserver(obs))
		h.Configure(func(h *Host) error { h.Add(b.fake("added")); return errBoom })
		h.Configure(func(*Host) error { b.add("next step"); return nil })
		b.start(b.fake("a"))
		if err := b.returned(); !errors.Is(err, errBoom) {
			t.Errorf("Run = %v, want %v", err, errBoom)
		}
		equal(t, "calls", b.all(), nil)
		equal(t, "events", obs.kinds(), nil)
	})
}

func TestAConfigureStepAddedOnceTheyHaveRunStopsTheHost(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.run(nil, b.fake("a"))
		b.host.Configure(func(*Host) error { b.add("late step"); return nil })
		wantMessage(t, b.returned(), "host: configure step added after the steps have run")
		equal(t, "calls", b.all(), []string{"start a", "stop a"})
	})
}

func TestAConfigureStepRacingRunIsCalledOrStopsTheHost(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		h := b.build()
		go h.Configure(func(*Host) error { b.add("step"); return nil })
		b.start(b.fake("a"))
		if slices.Contains(b.all(), "step") {
			b.stillRunning()
			b.cancel()
			if err := b.returned(); err != nil {
				t.Errorf("Run = %v, want nil", err)
			}
		} else {
			wantMessage(t, b.returned(), "host: configure step added after the steps have run")
		}
		b.stoppedOnce()
	})
}

// doneHook is a context that calls hook on the first call of Done, which context.WithCancel makes on
// its parent.
type doneHook struct {
	context.Context
	once sync.Once
	hook func()
}

func (c *doneHook) Done() <-chan struct{} {
	c.once.Do(c.hook)
	return c.Context.Done()
}

// The Host goes live with mu held, as it is when nextStep finds no step left. Were mu free in
// between, a step added there would neither be called nor stop the Host.
func TestTheHostGoesLiveInTheSameLockThatFindsNoStepLeft(t *testing.T) {
	h := newHost(t, nil)
	var called, free bool
	ctx := &doneHook{Context: t.Context(), hook: func() {
		called = true
		if h.mu.TryLock() {
			h.mu.Unlock()
			free = true
		}
	}}
	if err := h.Run(ctx); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	if !called {
		t.Error("Run never called Done of its context")
	}
	if free {
		t.Error("mu was free as the Host went live, want it held")
	}
}

func TestRunIsCalledOnce(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.run(nil, b.fake("a"))
		if err := b.host.Run(t.Context()); !errors.Is(err, errStarted) {
			t.Errorf("second Run = %v, want %v", err, errStarted)
		}
		b.stillRunning()
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if err := b.host.Run(t.Context()); !errors.Is(err, errStarted) {
			t.Errorf("Run once stopped = %v, want %v", err, errStarted)
		}
		b.stoppedOnce()
	})
}

func TestAHostWithNothingToRunReturns(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs := &observed{}
		b.run([]Option{WithObserver(obs)})
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		equal(t, "events", obs.kinds(), []string{"ready", "stopping"})
	})
}

func TestAHostWithNothingToRunReturnsUnderACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	obs := &observed{}
	if err := newHost(t, []Option{WithObserver(obs)}).Run(ctx); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	equal(t, "events", obs.kinds(), []string{"stopping"})
}

func TestMembersWalksTheGroupsAndLeavesOutWhatIsHeld(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		task := b.fake("task")
		h := b.build()
		h.Add(fakeOrdered{b.fake("z"), OrderFirst}, NewGroup("g", b.fake("b"), NewGroup("inner", b.fake("c"))), fakeTask{task})
		want := []string{"z", "g", "b", "inner", "c", "task"}
		equal(t, "members before Run", names(h.Members()), want)
		b.start()
		h.Add(NewGroup("late", b.fake("d")))
		equal(t, "members while a batch is held", names(h.Members()), want)
		task.exit(nil)
		b.stillRunning()
		equal(t, "members once it started", names(h.Members()), append(want, "late", "d"))
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	})
}

func TestAHandlerThatAddsServices(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs := &observed{}
		h := b.build(WithObserver(obs))
		returned := make(chan struct{})
		b.start(b.fake("a"), NewTask("handler", func(context.Context) error {
			h.Add(fakeOrdered{b.fake("last"), OrderLast}, b.fake("x"))
			h.Add(fakeOrdered{b.fake("first"), OrderFirst})
			<-returned
			return nil
		}))
		equal(t, "starts while the handler runs", b.of("start"), []string{"a"})
		if n := obs.count(EventReady); n != 0 {
			t.Errorf("%d ready events while a batch is held", n)
		}
		close(returned)
		b.stillRunning()
		equal(t, "starts", b.of("start"), []string{"a", "first", "x", "last"})
		if kinds := obs.kinds(); obs.count(EventReady) != 1 || kinds[len(kinds)-1] != "ready" {
			t.Errorf("events = %v, want one ready, after the batch", kinds)
		}
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		if n := obs.count(EventReady); n != 1 {
			t.Errorf("%d ready events, want 1", n)
		}
		b.stoppedOnce()
	})
}

func TestAServiceAddedByTheOnlyTaskKeepsTheHostRunning(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		h := b.build()
		b.start(NewTask("handler", func(context.Context) error { h.Add(b.fake("server")); return nil }))
		b.stillRunning()
		equal(t, "starts", b.of("start"), []string{"server"})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestABatchMayHoldATaskThatAddsTheNext(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs := &observed{}
		h := b.build(WithObserver(obs))
		b.start(NewTask("one", func(context.Context) error {
			h.Add(b.fake("x"), NewTask("two", func(context.Context) error { h.Add(b.fake("y")); return nil }))
			return nil
		}))
		b.stillRunning()
		equal(t, "starts", b.of("start"), []string{"x", "y"})
		if n := obs.count(EventReady); n != 1 {
			t.Errorf("%d ready events, want 1", n)
		}
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestATaskInsideAGroupOfServicesHoldsAndReleasesABatch(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs, task := &observed{}, b.fake("task")
		b.run([]Option{WithObserver(obs)}, NewGroup("outer", NewGroup("inner", b.fake("s"), fakeTask{task})))
		b.host.Add(b.fake("x"))
		b.stillRunning()
		equal(t, "starts while the task runs", b.of("start"), []string{"s", "task"})
		task.exit(nil)
		b.stillRunning()
		equal(t, "starts", b.of("start"), []string{"s", "task", "x"})
		if n := obs.count(EventReady); n != 1 {
			t.Errorf("%d ready events, want 1", n)
		}
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestABatchWaitsForTheLastOfTwoTasks(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		one, two := b.fake("one"), b.fake("two")
		b.run(nil, fakeTask{one}, fakeTask{two})
		b.host.Add(b.fake("x"))
		one.exit(nil)
		b.stillRunning()
		b.host.Add(fakeOrdered{b.fake("y"), -1})
		equal(t, "starts while one runs", b.of("start"), []string{"one", "two"})
		two.exit(nil)
		b.stillRunning()
		equal(t, "starts", b.of("start"), []string{"one", "two", "y", "x"})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

// TestTwoTasksFinishingAtOnce lets the scheduler interleave two Tasks that each add a service and
// then finish: both services start, once, in one batch.
func TestTwoTasksFinishingAtOnce(t *testing.T) {
	for range 100 {
		inBubble(t, func(t *testing.T, b *bench) {
			obs := &observed{}
			h := b.build(WithObserver(obs))
			begin := make(chan struct{})
			handler := func(name string, order int) Task {
				return NewTask("task "+name, func(context.Context) error {
					<-begin
					h.Add(fakeOrdered{b.fake(name), order})
					return nil
				})
			}
			b.start(handler("x", 2), NewGroup("g", handler("y", 1), b.fake("s")))
			close(begin)
			b.stillRunning()
			equal(t, "starts", b.of("start"), []string{"s", "y", "x"})
			if n := obs.count(EventReady); n != 1 {
				t.Errorf("%d ready events, want 1", n)
			}
			b.cancel()
			if err := b.returned(); err != nil {
				t.Errorf("Run = %v, want nil", err)
			}
			b.stoppedOnce()
		})
	}
}

// TestATaskFailingAsAnotherFinishes is the same race with a failure in it, two Groups deep, where
// the Host learns of it last.
func TestATaskFailingAsAnotherFinishes(t *testing.T) {
	for range 100 {
		inBubble(t, func(t *testing.T, b *bench) {
			good, bad := b.fake("good"), b.fake("bad")
			b.run(nil, fakeTask{good}, NewGroup("outer", NewGroup("inner", fakeTask{bad})))
			b.host.Add(b.fake("never"))
			go good.exit(nil)
			go bad.exit(errBoom)
			wantErrors(t, b.returned(), errBoom)
			equal(t, "starts", b.of("start"), []string{"good", "bad"})
			b.stoppedOnce()
		})
	}
}

func TestABatchIsDroppedWhenTheHostStops(t *testing.T) {
	tests := []struct {
		name string
		stop func(b *bench, task, service *fake)
		want error
	}{
		{"the task fails", func(_ *bench, task, _ *fake) { task.exit(errBoom) }, errBoom},
		{"the task panics", func(_ *bench, task, _ *fake) { task.exit(&PanicError{Member: "task", Value: errBoom}) }, errBoom},
		{"the task asks to stop", func(_ *bench, task, _ *fake) { task.exit(ErrStop) }, nil},
		{"a service fails", func(_ *bench, _, service *fake) { service.exit(errBoom) }, errBoom},
		{"a service asks to stop", func(_ *bench, _, service *fake) { service.exit(ErrStop) }, nil},
		{"the context is cancelled", func(b *bench, _, _ *fake) { b.cancel() }, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				obs, task, service := &observed{}, b.fake("task"), b.fake("service")
				b.run([]Option{WithObserver(obs)}, service, fakeTask{task})
				b.host.Add(b.fake("never"))
				// A Task that finishes while everything stops does not release the batch either.
				task.onStop = func(context.Context) error { task.exit(nil); return nil }
				tt.stop(b, task, service)
				err := b.returned()
				if tt.want == nil && err != nil {
					t.Errorf("Run = %v, want nil", err)
				}
				if tt.want != nil {
					wantErrors(t, err, tt.want)
				}
				equal(t, "starts", b.of("start"), []string{"service", "task"})
				if n := obs.count(EventReady); n != 0 {
					t.Errorf("%d ready events, want none", n)
				}
				b.host.Add(b.fake("after"))
				b.stoppedOnce()
			})
		})
	}
}

func TestAnIsolatedPanicOfATaskDropsTheBatch(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs, bad, good := &observed{}, b.fake("bad"), b.fake("good")
		b.run([]Option{WithObserver(obs), WithPanicPolicy(PanicIsolate)}, b.fake("a"), fakeTask{bad}, fakeTask{good})
		b.host.Add(b.fake("x"))
		bad.exit(&PanicError{Member: "bad", Value: errBoom})
		b.stillRunning()
		b.host.Add(b.fake("y"))
		good.exit(nil)
		b.stillRunning()
		equal(t, "starts", b.of("start"), []string{"a", "bad", "good"})
		if n := obs.count(EventReady); n != 0 {
			t.Errorf("%d ready events with members that never started", n)
		}
		b.cancel()
		wantErrors(t, b.returned(), errBoom)
		b.stoppedOnce()
	})
}

func TestAnIsolatedPanicWithNothingHeldLeavesTheHostReady(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs, bad := &observed{}, b.fake("bad")
		b.run([]Option{WithObserver(obs), WithPanicPolicy(PanicIsolate)}, b.fake("a"), fakeTask{bad})
		bad.exit(&PanicError{Member: "bad", Value: errBoom})
		b.stillRunning()
		if n := obs.count(EventReady); n != 1 {
			t.Errorf("%d ready events, want 1", n)
		}
		b.cancel()
		wantErrors(t, b.returned(), errBoom)
	})
}

func TestAnIsolatedPanicWithNothingHeldKeepsLaterBatches(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		obs, bad, good := &observed{}, b.fake("bad"), b.fake("good")
		b.run([]Option{WithObserver(obs), WithPanicPolicy(PanicIsolate)}, b.fake("a"), fakeTask{bad}, fakeTask{good})
		bad.exit(&PanicError{Member: "bad", Value: errBoom})
		b.stillRunning()
		b.host.Add(b.fake("x"))
		good.exit(nil)
		b.stillRunning()
		equal(t, "starts", b.of("start"), []string{"a", "bad", "good", "x"})
		if n := obs.count(EventReady); n != 1 {
			t.Errorf("%d ready events, want 1", n)
		}
		b.cancel()
		wantErrors(t, b.returned(), errBoom)
		b.stoppedOnce()
	})
}

func TestAddingWithNoTaskRunningStopsTheHost(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			b.run(nil, b.fake("a"), NewGroup("g", b.fake("b")))
			b.host.Add()
			b.stillRunning()
			b.host.Add(b.fake("late"))
			b.host.Add(b.fake("later"))
			wantErrors(t, b.returned(), ErrLateAdd)
			equal(t, "starts", b.of("start"), []string{"a", "b"})
			b.stoppedOnce()
		})
	})
	t.Run("once the task has finished", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			task := b.fake("task")
			b.run(nil, b.fake("a"), fakeTask{task})
			task.exit(nil)
			b.stillRunning()
			b.host.Add(b.fake("late"))
			wantErrors(t, b.returned(), ErrLateAdd)
			b.stoppedOnce()
		})
	})
	t.Run("while only a companion that completes runs", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			b.run(nil, b.fake("a"), struct {
				fakeTask
				companionRole
			}{fakeTask: fakeTask{b.fake("both")}})
			b.host.Add(b.fake("late"))
			wantErrors(t, b.returned(), ErrLateAdd)
			b.stoppedOnce()
		})
	})
	t.Run("in the start of a service", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			h, adds := b.build(), b.fake("adds")
			adds.onStart = func(context.Context) error { h.Add(b.fake("late")); return nil }
			b.start(adds, b.fake("never"))
			wantErrors(t, b.returned(), ErrLateAdd)
			equal(t, "starts", b.of("start"), []string{"adds"})
			b.stoppedOnce()
		})
	})
	t.Run("with a stop problem", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			a := b.fake("a")
			a.onStop = func(context.Context) error { a.exit(nil); return errBoom }
			b.run(nil, a)
			b.host.Add(b.fake("late"))
			wantErrors(t, b.returned(), ErrLateAdd, errBoom)
		})
	})
}

type companionRole struct{}

func (companionRole) Companion() bool { return true }

// undecided is a Task whose Completes says what it is told to.
type undecided struct {
	*fake
	completes bool
}

func (u undecided) Completes() bool { return u.completes }

func TestAddingInTheStartOfATask(t *testing.T) {
	for _, completes := range []bool{true, false} {
		t.Run(fmt.Sprintf("completes %v", completes), func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				h, adds := b.build(), b.fake("adds")
				adds.onStart = func(context.Context) error { h.Add(b.fake("x")); return nil }
				b.start(undecided{adds, completes}, undecided{b.fake("a"), false})
				if !completes {
					wantErrors(t, b.returned(), ErrLateAdd)
					equal(t, "starts", b.of("start"), []string{"adds"})
					b.stoppedOnce()
					return
				}
				b.stillRunning()
				equal(t, "starts while it runs", b.of("start"), []string{"adds", "a"})
				adds.exit(nil)
				b.stillRunning()
				equal(t, "starts", b.of("start"), []string{"adds", "a", "x"})
				b.cancel()
				if err := b.returned(); err != nil {
					t.Errorf("Run = %v, want nil", err)
				}
				b.stoppedOnce()
			})
		})
	}
}

func TestAFailureInABatchStopsEverything(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		task, bad := b.fake("task"), b.fake("bad")
		bad.onStart = func(context.Context) error { return errBoom }
		b.run(nil, b.fake("a"), fakeTask{task})
		b.host.Add(b.fake("x"), bad, b.fake("never"))
		task.exit(nil)
		wantErrors(t, b.returned(), errBoom)
		equal(t, "starts", b.of("start"), []string{"a", "task", "x", "bad"})
		b.stoppedOnce()
	})
}

func TestABatchCannotReuseAName(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		task := b.fake("task")
		b.run(nil, b.fake("a"), fakeTask{task})
		b.host.Add(b.fake("x"), b.fake("a"))
		task.exit(nil)
		wantMessage(t, b.returned(), `host: two members share the name "a"`)
		equal(t, "starts", b.of("start"), []string{"a", "task"})
		b.stoppedOnce()
	})
}

func TestABatchHasAStartTimeoutOfItsOwn(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		task, hung := b.fake("task"), b.fake("hung")
		hung.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		b.run([]Option{WithStartTimeout(time.Second)}, fakeTask{task})
		b.clock.Advance(time.Hour)
		b.host.Add(hung)
		task.exit(nil)
		b.stillRunning()
		b.clock.Advance(time.Second)
		wantErrors(t, b.returned(), ErrStartTimeout)
		b.stoppedOnce()
	})
}

// TestAddsRacingTheEnd lets the scheduler interleave Adds with the exit of the last Task: whatever
// comes first, an Add is started, refused with ErrLateAdd or dropped with the stop, and what was
// started is stopped.
func TestAddsRacingTheEnd(t *testing.T) {
	for range 200 {
		inBubble(t, func(t *testing.T, b *bench) {
			task := b.fake("task")
			b.run(nil, fakeTask{task})
			go task.exit(nil)
			go b.host.Add(b.fake("x"))
			synctest.Wait()
			if started := slices.Contains(b.of("start"), "x"); started {
				b.stillRunning()
				b.cancel()
			}
			if err := b.returned(); err != nil && !errors.Is(err, ErrLateAdd) {
				t.Errorf("Run = %v, want nil or %v", err, ErrLateAdd)
			}
			b.stoppedOnce()
		})
	}
}

func TestTheHostReturnsItsClockAndTimeouts(t *testing.T) {
	h := newHost(t, nil)
	if !clock.IsSystem(h.Clock()) || h.StartTimeout() != 30*time.Second || h.Grace() != 10*time.Second {
		t.Errorf("defaults = %v, %v, %v; want the system clock, 30s and 10s", h.Clock(), h.StartTimeout(), h.Grace())
	}
	clk := clocktest.New(time.Unix(0, 0))
	h = newHost(t, []Option{WithClock(clk), WithStartTimeout(time.Minute), WithGrace(time.Hour)})
	if h.Clock() != clk || h.StartTimeout() != time.Minute || h.Grace() != time.Hour {
		t.Errorf("got %v, %v, %v; want what the Options set", h.Clock(), h.StartTimeout(), h.Grace())
	}
}

func TestObserveGivesAnEventToEveryObserver(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		given, member := &observed{}, observingFake{b.fake("a"), &observed{}}
		b.run([]Option{WithObserver(given)}, member)
		b.clock.Advance(time.Second)
		b.host.Observe(t.Context(), Event{Kind: EventReloadFailed, Member: "a", Err: errBoom, Time: b.begun})
		for _, o := range []*observed{given, member.observed} {
			got := o.events[len(o.events)-1]
			if got.Kind != EventReloadFailed || got.Member != "a" || got.Err != errBoom || !got.Time.Equal(b.begun.Add(time.Second)) {
				t.Errorf("event = %+v, want the one given at the time of the clock", got)
			}
		}
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	})
}

// wantAbandoned fails the test unless, once every goroutine is blocked, Abandoned reports want.
func (b *bench) wantAbandoned(when string, want bool) {
	b.t.Helper()
	synctest.Wait()
	if got := b.host.Abandoned(); got != want {
		b.t.Errorf("Abandoned %s = %t, want %t", when, got, want)
	}
}

func TestNothingIsAbandonedByARunThatWaitedForEverything(t *testing.T) {
	tests := []struct {
		name string
		// members builds the members, given one that asks for everything to stop once it has started.
		members func(b *bench, asks Service) []Service
		want    error
	}{
		{"no member", func(*bench, Service) []Service { return nil }, nil},
		{"a service", func(b *bench, asks Service) []Service { return []Service{b.fake("a"), asks} }, nil},
		{"a completed Task", func(b *bench, _ Service) []Service {
			return []Service{fakeCompanion{b.fake("c")}, NewTask("task", func(context.Context) error { return nil })}
		}, nil},
		{"a Group", func(b *bench, asks Service) []Service {
			return []Service{NewGroup("g", b.fake("a"), NewGroup("inner", b.fake("b"), asks))}
		}, nil},
		{"a failed Start", func(b *bench, _ Service) []Service {
			bad := b.fake("bad")
			bad.onStart = func(context.Context) error { return errBoom }
			return []Service{b.fake("a"), NewGroup("g", bad)}
		}, errBoom},
		{"a failed Stop of a member that exited", func(b *bench, asks Service) []Service {
			bad := b.fake("bad")
			bad.onStop = func(context.Context) error { bad.exit(nil); return errBoom }
			return []Service{bad, asks}
		}, errBoom},
		{"a Stop that panicked of a member that exited", func(b *bench, asks Service) []Service {
			bad := b.fake("bad")
			bad.onStop = func(context.Context) error { bad.exit(nil); panic(errBoom) }
			return []Service{bad, asks}
		}, errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Abandoned is read with nothing between it and the return of Run, which the scheduler
			// may interleave with the end of the calls Run waited for.
			for range 50 {
				inBubble(t, func(t *testing.T, b *bench) {
					asks := NewService("asks", func(context.Context) error { return ErrStop })
					h := newHost(t, []Option{WithClock(b.clock)}, tt.members(b, asks)...)
					err := h.Run(t.Context())
					if h.Abandoned() {
						t.Error("Abandoned = true, want false")
					}
					if !errors.Is(err, tt.want) {
						t.Errorf("Run = %v, want %v", err, tt.want)
					}
				})
			}
		})
	}
}

func TestAStopNotWaitedForIsAbandonedUntilItReturns(t *testing.T) {
	// The grace period is spent before the Stop of the Task, which has completed, is called.
	tests := []struct {
		name  string
		spent EventKind // the event of z at which z has exited and the grace period ends
	}{
		{"an Observer outlasts the grace period", EventMemberStopped},
		{"a member exits at the deadline", EventMemberStopping},
	}
	for _, tt := range tests {
		for _, grouped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/grouped %t", tt.name, grouped), func(t *testing.T) {
				inBubble(t, func(t *testing.T, b *bench) {
					release := make(chan struct{})
					task, z := b.fake("task"), b.fake("z")
					task.onStop = func(context.Context) error { <-release; return nil }
					spend := on{tt.spent, "z", func() { z.exit(nil); b.clock.Advance(defaultGrace) }}
					members := []Service{fakeTask{task}, z}
					if grouped {
						members = []Service{NewGroup("g", members...)}
					}
					b.run([]Option{WithObserver(spend)}, members...)
					task.exit(nil)
					b.stillRunning()
					b.cancel()
					if err := b.returned(); err != nil {
						t.Errorf("Run = %v, want nil", err)
					}
					b.wantAbandoned("while the Stop is blocked", true)
					close(release)
					b.wantAbandoned("once the Stop has returned", false)
				})
			})
		}
	}
}

func TestAMemberThatRunsOnIsAbandonedUntilItExits(t *testing.T) {
	tests := []struct {
		name string
		stop error
		in   func(Service) Service
		want string
	}{
		{"failed Stop", errBoom, func(s Service) Service { return s }, `host: stop "bad": boom`},
		{"Stop that returned nil", nil, func(s Service) Service { return s }, `host: "bad": host: stop timed out`},
		{"failed Stop in a nested Group", errBoom,
			func(s Service) Service { return NewGroup("g", NewGroup("inner", s)) },
			`host: stop "g": host: stop "inner": host: stop "bad": boom`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				bad := b.fake("bad")
				bad.onStop = func(context.Context) error { return tt.stop }
				b.run(nil, tt.in(bad))
				b.cancel()
				b.stillRunning()
				b.clock.Advance(defaultGrace)
				wantMessage(t, b.returned(), tt.want)
				b.wantAbandoned("while the member runs", true)
				bad.exit(nil)
				b.wantAbandoned("once the member has exited", false)
			})
		})
	}
}

func TestAStartThatOutlastsRunIsAbandonedUntilItsMemberExits(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		release := make(chan struct{})
		slow := b.fake("slow")
		slow.onStart = func(context.Context) error { <-release; return nil }
		slow.onStop = func(context.Context) error { return nil }
		b.run(nil, slow)
		b.cancel()
		b.clock.Advance(defaultGrace)
		wantErrors(t, b.returned(), ErrStopTimeout)
		b.wantAbandoned("while the Start is blocked", true)
		close(release)
		b.wantAbandoned("while the member runs", true)
		slow.exit(nil)
		b.wantAbandoned("once the member has exited", false)
	})
}

func TestTheStopIsAbandonedAfterASecondSignalUntilItEnds(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		signals := b.useSignals()
		first, last := make(chan struct{}), make(chan struct{})
		a, z := b.fake("a"), b.fake("z")
		a.onStop = func(context.Context) error { <-last; a.exit(nil); return nil }
		z.onStop = func(context.Context) error { <-first; z.exit(nil); return nil }
		b.start(a, z)
		signals <- os.Interrupt
		signals <- os.Interrupt
		if err := b.returned(); err != ErrInterrupted {
			t.Errorf("Run = %v, want %v", err, ErrInterrupted)
		}
		b.wantAbandoned("while the first Stop is blocked", true)
		close(first)
		b.wantAbandoned("while the last Stop is blocked", true)
		close(last)
		b.wantAbandoned("once every member has stopped", false)
		b.stoppedOnce()
	})
}
