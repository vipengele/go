package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

var (
	_ Task      = (*Group)(nil)
	_ Companion = (*Group)(nil)
	_ Adder     = (*Group)(nil)
)

func TestWhatAGroupIsFollowsFromItsMembers(t *testing.T) {
	b := &bench{journal: &journal{}}
	service, task, companion := b.fake("s"), fakeTask{b.fake("t")}, fakeCompanion{b.fake("c")}
	tests := []struct {
		name                 string
		members              []Service
		completes, companion bool
	}{
		{"nothing", nil, true, false},
		{"tasks", []Service{task, task}, true, false},
		{"a task and a service", []Service{task, service}, false, false},
		{"a task and a companion", []Service{task, companion}, true, false},
		{"a service and a companion", []Service{service, companion}, false, false},
		{"companions", []Service{companion, companion}, false, true},
		{"a group of tasks", []Service{NewGroup("g", task)}, true, false},
		{"a group of services", []Service{NewGroup("g", service), task}, false, false},
		{"a group of companions", []Service{NewGroup("g", companion)}, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGroup("it", tt.members...)
			if got := g.Completes(); got != tt.completes {
				t.Errorf("Completes = %v, want %v", got, tt.completes)
			}
			if got := g.Companion(); got != tt.companion {
				t.Errorf("Companion = %v, want %v", got, tt.companion)
			}
		})
	}
}

func TestGroupsStartAndStopInTheirPlace(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		inner := NewGroup("inner", b.fake("c"), fakeOrdered{b.fake("b"), -1})
		outer := NewGroup("outer", inner)
		outer.Add(b.fake("d"))
		b.run(nil, b.fake("a"), outer, b.fake("e"))
		equal(t, "starts", b.of("start"), []string{"a", "b", "c", "d", "e"})
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestAGroupWithAFailedMemberKeepsItsPlaceInTheStopOrder(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		bad := b.fake("bad")
		b.run(nil, b.fake("a"), NewGroup("g", b.fake("b"), bad, b.fake("c")), b.fake("z"))
		bad.exit(nil)
		err := b.returned()
		wantErrors(t, err, ErrServiceExited)
		wantMessage(t, err, `host: "g": host: "bad": host: service exited before it was stopped`)
		b.stoppedOnce()
	})
}

func TestAStartFailureInAGroup(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		bad := b.fake("bad")
		bad.onStart = func(context.Context) error { return errBoom }
		b.run(nil, b.fake("a"), NewGroup("g", b.fake("b"), bad, b.fake("never")), b.fake("never either"))
		wantMessage(t, b.returned(), `host: "g": host: "bad": boom`)
		equal(t, "starts", b.of("start"), []string{"a", "b", "bad"})
		b.stoppedOnce()
	})
}

func TestAGroupSharesTheStartDeadline(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		slow, hung := b.fake("slow"), b.fake("hung")
		slow.onStart = func(ctx context.Context) error { return b.clock.Sleep(ctx, 20*time.Second) }
		hung.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		b.run(nil, slow, NewGroup("g", hung))
		b.clock.Advance(20 * time.Second)
		b.stillRunning()
		b.clock.Advance(10 * time.Second)
		err := b.returned()
		wantErrors(t, err, ErrStartTimeout)
		wantMessage(t, err, `host: "g": host: "hung": host: start timed out`)
		b.stoppedOnce()
	})
}

func TestAGroupSharesTheGracePeriod(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		slowly := func(f *fake, d time.Duration) *fake {
			f.onStop = func(ctx context.Context) error {
				if dl, _ := ctx.Deadline(); !dl.Equal(b.begun.Add(10 * time.Second)) {
					t.Errorf("%s has the stop deadline %v, want that of the run", f.name, dl)
				}
				err := b.clock.Sleep(ctx, d)
				f.exit(nil)
				return err
			}
			return f
		}
		release := make(chan struct{})
		defer close(release)
		hung := b.fake("c")
		hung.onStop = func(context.Context) error { <-release; return nil }
		// 4s + 4s leave 2s of the 10s to c, which hangs; b and a get none.
		b.run([]Option{WithGrace(10 * time.Second)},
			b.fake("a"),
			NewGroup("g", b.fake("b"), NewGroup("inner", hung), slowly(b.fake("d"), 4*time.Second)),
			slowly(b.fake("e"), 4*time.Second))
		b.cancel()
		for range 9 {
			synctest.Wait()
			b.clock.Advance(time.Second)
		}
		b.stillRunning()
		equal(t, "stops within the grace", b.of("stop"), []string{"e", "d", "c"})
		b.clock.Advance(time.Second)

		// The Group's error names each of its members that did not stop.
		err := b.returned()
		wantErrors(t, err, ErrStopTimeout, ErrStopTimeout)
		wantMessage(t, err, `host: stop "g": host: stop "inner": host: "c": host: stop timed out`+"\n"+
			`host: "b": host: stop timed out`+"\n"+
			`host: "a": host: stop timed out`)
		// The Stops called once the grace has ended are not waited for, so they come in any order.
		synctest.Wait()
		stops := b.of("stop")
		slices.Sort(stops[3:])
		equal(t, "stops", stops, []string{"e", "d", "c", "a", "b"})
	})
}

func TestAGroupStoppedAfterTheGraceStillReportsItsProblems(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		release := make(chan struct{})
		defer close(release)
		hung := b.fake("hung")
		hung.onStop = func(context.Context) error { <-release; return nil }
		p := b.fake("p")
		b.run([]Option{WithPanicPolicy(PanicIsolate), WithGrace(10 * time.Second)},
			NewGroup("g", p, b.fake("b")), hung)
		p.exit(&PanicError{Member: "p", Value: errBoom})
		b.stillRunning()
		b.cancel()
		b.clock.Advance(10 * time.Second)

		err := b.returned()
		var pe *PanicError
		if !errors.Is(err, ErrStopTimeout) || !errors.As(err, &pe) {
			t.Errorf("error = %v, want %v and a %T", err, ErrStopTimeout, pe)
		}
		wantMessage(t, err, `host: "hung": host: stop timed out`+"\n"+
			`host: stop "g": host: "p" panicked: boom`+"\n"+
			`host: "b": host: stop timed out`)
		// The Stops called once the grace has ended are not waited for, so they come in any order.
		synctest.Wait()
		stops := b.of("stop")
		slices.Sort(stops[1:])
		equal(t, "stops", stops, []string{"hung", "b", "p"})
	})
}

func TestAGroupOfTasksCompletesAndItsCompanionsStopWithTheRest(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		one, two := b.fake("one"), b.fake("two")
		g := NewGroup("g", fakeCompanion{b.fake("c")}, fakeTask{one}, fakeTask{two})
		b.run(nil, b.fake("a"), g)
		one.exit(nil)
		synctest.Wait()
		select {
		case <-g.Done():
			t.Fatal("the Group is done while a task runs")
		default:
		}
		two.exit(nil)
		b.stillRunning()
		<-g.Done()
		equal(t, "stops", b.of("stop"), nil)
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestACompanionThatEndsAfterTheWorkOfItsGroupStopsEverything(t *testing.T) {
	for _, tt := range []struct {
		name string
		exit error
		want []error
	}{
		{"failed", errBoom, []error{errBoom}},
		{"asked to stop", ErrStop, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				companion, task := b.fake("c"), b.fake("task")
				g := NewGroup("g", fakeCompanion{companion}, fakeTask{task})
				b.run(nil, b.fake("a"), g)
				task.exit(nil)
				b.stillRunning()
				<-g.Done()
				companion.exit(tt.exit)
				err := b.returned()
				if tt.want == nil && err != nil {
					t.Errorf("run = %v, want nil", err)
				}
				wantErrors(t, err, tt.want...)
				if err := g.Err(); err != nil {
					t.Errorf("Err = %v, want nil", err)
				}
				b.stoppedOnce()
			})
		})
	}
}

func TestAGroupOfCompanionsStaysAndKeepsNothingRunning(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		task := b.fake("task")
		b.run(nil, NewGroup("g", fakeCompanion{b.fake("c")}), fakeTask{task})
		b.stillRunning()
		task.exit(nil)
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestAnEmptyGroupCompletes(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		b.run(nil, NewGroup("g"))
		if err := b.returned(); err != nil {
			t.Errorf("run = %v, want nil", err)
		}
	})
}

// A Service may end because of what began the stop, before its own Stop is called.
func TestANilExitOnceEverythingIsStoppingIsCleanInAGroupToo(t *testing.T) {
	for _, cancelled := range []bool{true, false} {
		t.Run(fmt.Sprintf("cancelled=%v", cancelled), func(t *testing.T) {
			inBubble(t, func(t *testing.T, b *bench) {
				f, bad, z := b.fake("f"), b.fake("bad"), b.fake("z")
				z.onStop = func(context.Context) error { return nil }
				b.run(nil, NewGroup("g", f), bad, z)
				if cancelled {
					b.cancel()
				} else {
					bad.exit(errBoom)
				}
				b.stillRunning()
				f.exit(nil)
				b.stillRunning() // a Group that still judged exits has failed by now
				z.exit(nil)
				if err := b.returned(); cancelled && err != nil {
					t.Errorf("run = %v, want nil", err)
				} else if !cancelled {
					wantErrors(t, err, errBoom)
				}
				b.stoppedOnce()
			})
		})
	}
}

func TestAddingToAStartedGroupFailsIt(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			g := NewGroup("g", b.fake("b"))
			b.run(nil, b.fake("a"), g)
			g.Add()
			b.stillRunning()
			g.Add(b.fake("late"))
			g.Add(b.fake("later"))
			wantErrors(t, b.returned(), ErrGroupStarted)
			equal(t, "starts", b.of("start"), []string{"a", "b"})
			b.stoppedOnce()
		})
	})
	t.Run("starting", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			g := NewGroup("g")
			adds := b.fake("adds")
			adds.onStart = func(context.Context) error { g.Add(b.fake("late")); return nil }
			g.Add(adds, b.fake("never"))
			b.run(nil, g)
			wantErrors(t, b.returned(), ErrGroupStarted)
			equal(t, "starts", b.of("start"), []string{"adds"})
			b.stoppedOnce()
		})
	})
	t.Run("completed", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			g := NewGroup("g")
			b.run(nil, b.fake("a"), g)
			b.stillRunning()
			g.Add(b.fake("late"))
			g.Add(b.fake("later"))
			wantErrors(t, b.returned(), ErrGroupStarted)
			equal(t, "starts", b.of("start"), []string{"a"})
			b.stoppedOnce()
		})
	})
	t.Run("as its last task exits", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			g := NewGroup("g")
			last := &hooksErr{fakeTask: fakeTask{b.fake("last")}, hook: func() { g.Add(b.fake("late")) }}
			g.Add(last)
			b.run(nil, b.fake("a"), g)
			last.exit(nil)
			wantErrors(t, b.returned(), ErrGroupStarted)
			equal(t, "starts", b.of("start"), []string{"a", "last"})
			b.stoppedOnce()
		})
	})
	t.Run("racing the exit of its last task", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			last := b.fake("last")
			g := NewGroup("g", fakeTask{last})
			b.run(nil, b.fake("a"), g)
			go last.exit(nil)
			go g.Add(b.fake("late"))
			wantErrors(t, b.returned(), ErrGroupStarted)
			equal(t, "starts", b.of("start"), []string{"a", "last"})
			b.stoppedOnce()
		})
	})
	t.Run("completed and started by itself", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			g := NewGroup("g")
			if err := g.Start(t.Context()); err != nil {
				t.Fatalf("Start = %v", err)
			}
			<-g.Done()
			g.Add(b.fake("late"))
			wantErrors(t, g.Stop(t.Context()), ErrGroupStarted)
			equal(t, "calls", b.all(), nil)
		})
	})
	t.Run("stopped", func(t *testing.T) {
		inBubble(t, func(t *testing.T, b *bench) {
			g := NewGroup("g", b.fake("b"))
			b.run(nil, g)
			b.cancel()
			if err := b.returned(); err != nil {
				t.Errorf("run = %v, want nil", err)
			}
			g.Add(b.fake("late"))
			equal(t, "starts", b.of("start"), []string{"b"})
		})
	})
}

// hooksErr is a Task whose Err calls hook, which lands once the Group has taken the exit and before
// its Done closes.
type hooksErr struct {
	fakeTask
	hook func()
}

func (h *hooksErr) Err() error {
	h.hook()
	return h.fakeTask.Err()
}

// wrapped hides the *Group from the engine, as a type that holds one does.
type wrapped struct{ Service }

func TestAGroupHeldByAnotherTypeStillSharesThePolicy(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		p := b.fake("p")
		b.run([]Option{WithPanicPolicy(PanicIsolate)}, wrapped{NewGroup("g", p, b.fake("b"))})
		p.exit(&PanicError{Member: "p", Value: errBoom})
		b.stillRunning()
		b.cancel()
		wantErrors(t, b.returned(), errBoom)
		b.stoppedOnce()
	})
}

func TestAGroupStartedByItself(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		f := b.fake("f")
		g := NewGroup("g", f)
		if err := g.Start(t.Context()); err != nil {
			t.Fatalf("Start = %v", err)
		}
		if err := g.Start(t.Context()); !errors.Is(err, errStarted) {
			t.Errorf("second Start = %v, want %v", err, errStarted)
		}
		if err := g.Err(); err != nil {
			t.Errorf("Err while running = %v, want nil", err)
		}
		f.exit(errBoom)
		<-g.Done()
		if err := g.Err(); !errors.Is(err, errBoom) {
			t.Errorf("Err = %v, want %v", err, errBoom)
		}
		for range 2 {
			if err := g.Stop(t.Context()); err != nil {
				t.Errorf("Stop = %v, want nil", err)
			}
		}
		b.stoppedOnce()
	})
}

func TestStopEndsARunningGroupStartedByItself(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		g := NewGroup("g", b.fake("a"), b.fake("z"))
		if err := g.Start(t.Context()); err != nil {
			t.Fatalf("Start = %v", err)
		}
		if err := g.Stop(t.Context()); err != nil {
			t.Errorf("Stop = %v, want nil", err)
		}
		<-g.Done()
		if err := g.Err(); err != nil {
			t.Errorf("Err = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestStopWaitsForAnExitTheGroupIsHandling(t *testing.T) {
	inBubble(t, func(t *testing.T, b *bench) {
		release := make(chan struct{})
		slow := &hooksErr{fakeTask: fakeTask{b.fake("slow")}, hook: func() { <-release }}
		g := NewGroup("g", b.fake("a"), slow)
		if err := g.Start(t.Context()); err != nil {
			t.Fatalf("Start = %v", err)
		}
		slow.exit(nil)
		synctest.Wait()
		go func() { b.result <- g.Stop(t.Context()) }()
		b.stillRunning()
		equal(t, "stops while the exit is handled", b.of("stop"), nil)
		close(release)
		if err := b.returned(); err != nil {
			t.Errorf("Stop = %v, want nil", err)
		}
		b.stoppedOnce()
	})
}

func TestAGroupStoppedBeforeItStartsStartsNothing(t *testing.T) {
	j := &journal{}
	g := NewGroup("g", &fake{name: "f", journal: j, done: make(chan struct{})})
	if err := g.Stop(t.Context()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if err := g.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want it to wrap %v", err, context.Canceled)
	}
	equal(t, "calls", j.all(), nil)
}
