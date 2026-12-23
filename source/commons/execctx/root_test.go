package execctx

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
)

// The tests here share the static root, so none of them runs in parallel.

// resetRoot returns the static root to unstarted when t completes, for tests that call Start.
func resetRoot(t *testing.T) {
	t.Helper()
	t.Cleanup(root.reset)
}

func TestStartFreezesRoot(t *testing.T) {
	resetRoot(t)
	key := NewKey[string]("k")
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	c := clocktest.New(at)

	var rootCtx context.Context
	err := Start(func(ctx context.Context) error {
		rootCtx = ctx
		key.Set(ctx, "initial")
		if err := Start(nil); !errors.Is(err, ErrStarted) {
			t.Errorf("Start inside the initialiser = %v, want ErrStarted", err)
		}
		if err := ExecuteRoot(ctx, func(context.Context) error { return nil }); !errors.Is(err, ErrNotStarted) {
			t.Errorf("ExecuteRoot inside the initialiser = %v, want ErrNotStarted", err)
		}
		return nil
	}, WithServiceName("svc"), WithClock(c))
	if err != nil {
		t.Fatal(err)
	}
	key.Set(rootCtx, "late")
	if got, _ := key.Get(rootCtx); got != "initial" {
		t.Errorf("property after a late Set = %q, want initial", got)
	}

	n := nodeFrom(rootCtx)
	if got := CorrelationID(rootCtx); got != "" {
		t.Errorf("CorrelationID(root) = %q, want empty", got)
	}
	if n.parent != nil || n.name != "svc" || !n.started.Equal(at) || n.isClosed() {
		t.Errorf("root parent = %v, name = %q, started = %v, closed = %v", n.parent, n.name, n.started, n.isClosed())
	}
	if err := Start(func(context.Context) error {
		t.Error("a second Start ran its initialiser")
		return nil
	}); !errors.Is(err, ErrStarted) {
		t.Errorf("second Start = %v, want ErrStarted", err)
	}
	if got := ID(t.Context()); got != "" {
		t.Errorf("ID of a bare context = %q, want empty", got)
	}
}

func TestFailedInitialiserLeavesRootUnstarted(t *testing.T) {
	resetRoot(t)
	boom := errors.New("boom")
	if err := Start(func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Errorf("Start = %v, want boom", err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Start swallowed the initialiser's panic")
			}
		}()
		_ = Start(func(context.Context) error { panic("boom") })
	}()
	if err := ExecuteRoot(t.Context(), func(context.Context) error {
		t.Error("fn ran with no root")
		return nil
	}); !errors.Is(err, ErrNotStarted) {
		t.Errorf("ExecuteRoot = %v, want ErrNotStarted", err)
	}
	if err := Start(nil); err != nil {
		t.Errorf("Start after failures = %v", err)
	}
}

func TestExecuteRootKeepsContextWithoutItsNode(t *testing.T) {
	resetRoot(t)
	type valueKey struct{}
	key, caller := NewKey[string]("k"), NewKey[string]("caller")
	rootClock := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if err := Start(func(ctx context.Context) error {
		key.Set(ctx, "root")
		return nil
	}, WithServiceName("svc"), WithClock(rootClock)); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), valueKey{}, "kept"))
	defer cancel()
	ctx, done := NewUnitOfWork(ctx, WithServiceName("other"))
	defer done()
	key.Set(ctx, "caller")
	caller.Set(ctx, "caller")

	boom := errors.New("boom")
	var child *node
	err := ExecuteRoot(ctx, func(ctx context.Context) error {
		child = nodeFrom(ctx)
		if child.parent != root.node.Load() {
			t.Error("the node is not a child of the static root")
		}
		if child.clock != rootClock || child.name != "svc" {
			t.Errorf("clock = %v, name = %q, want the root's", child.clock, child.name)
		}
		if got := CorrelationID(ctx); got != "" {
			t.Errorf("CorrelationID = %q, want none of the caller's", got)
		}
		if got, _ := key.Get(ctx); got != "root" {
			t.Errorf("property = %q, want root", got)
		}
		if got, ok := caller.Get(ctx); ok {
			t.Errorf("read the caller's property %q", got)
		}
		if got := ctx.Value(valueKey{}); got != "kept" {
			t.Errorf("context value = %v, want kept", got)
		}
		cancel()
		if ctx.Err() == nil {
			t.Error("the caller's cancellation did not reach fn")
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Errorf("ExecuteRoot = %v, want boom", err)
	}
	if !child.isClosed() {
		t.Error("the child is open after ExecuteRoot")
	}

	_ = ExecuteRoot(t.Context(), func(ctx context.Context) error {
		if got := ServiceName(ctx); got != "runner" {
			t.Errorf("ServiceName = %q, want runner", got)
		}
		return nil
	}, WithServiceName("runner"))
}

func TestConcurrentStart(t *testing.T) {
	resetRoot(t)
	const starters = 16
	key := NewKey[int]("k")
	var initialised, succeeded atomic.Int32
	var wg, writers sync.WaitGroup
	stop := make(chan struct{})
	begin := make(chan struct{})

	for i := range starters {
		wg.Go(func() {
			<-begin
			err := Start(func(ctx context.Context) error {
				initialised.Add(1)
				key.Set(ctx, i)
				// Writes to the root until the test ends, across the freeze.
				writers.Go(func() {
					for v := starters; ; v++ {
						select {
						case <-stop:
							return
						default:
							key.Set(ctx, v)
						}
					}
				})
				return nil
			})
			switch {
			case err == nil:
				succeeded.Add(1)
			case !errors.Is(err, ErrStarted):
				t.Errorf("Start = %v, want nil or ErrStarted", err)
			}
		})
		wg.Go(func() {
			<-begin
			for {
				err := ExecuteRoot(t.Context(), func(ctx context.Context) error {
					first, ok := key.Get(ctx)
					if !ok {
						t.Error("the root was visible before its initialiser ran")
					}
					for range 100 {
						if got, _ := key.Get(ctx); got != first {
							t.Errorf("the root changed from %d to %d after it was visible", first, got)
							break
						}
					}
					return nil
				})
				if err == nil {
					return
				}
				if !errors.Is(err, ErrNotStarted) {
					t.Errorf("ExecuteRoot = %v, want nil or ErrNotStarted", err)
					return
				}
			}
		})
	}
	close(begin)
	wg.Wait()
	close(stop)
	writers.Wait()

	if initialised.Load() != 1 || succeeded.Load() != 1 {
		t.Errorf("initialisers run = %d, Starts succeeded = %d, want 1 and 1", initialised.Load(), succeeded.Load())
	}
}
