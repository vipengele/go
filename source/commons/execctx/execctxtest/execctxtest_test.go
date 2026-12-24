package execctxtest_test

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/execctx/execctxtest"
)

func TestStartResetsRootAtCleanup(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			key := execctx.NewKey[string]("run")
			execctxtest.Start(t, func(ctx context.Context) error {
				key.Set(ctx, name)
				return nil
			}, execctx.WithServiceName(name))

			err := execctx.ExecuteRoot(t.Context(), func(ctx context.Context) error {
				if got, _ := key.Get(ctx); got != name {
					t.Errorf("property = %q, want %q", got, name)
				}
				if got := execctx.ServiceName(ctx); got != name {
					t.Errorf("ServiceName = %q, want %q", got, name)
				}
				return nil
			})
			if err != nil {
				t.Errorf("ExecuteRoot = %v", err)
			}
		})
		err := execctx.ExecuteRoot(t.Context(), func(context.Context) error { return nil })
		if !errors.Is(err, execctx.ErrNotStarted) {
			t.Errorf("ExecuteRoot after cleanup = %v, want ErrNotStarted", err)
		}
	}
}

func TestResetResetsRootStartedByTheCodeUnderTest(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			execctxtest.Reset(t)
			if err := execctx.Start(nil); err != nil {
				t.Fatalf("Start = %v", err)
			}
		})
	}
	err := execctx.ExecuteRoot(t.Context(), func(context.Context) error { return nil })
	if !errors.Is(err, execctx.ErrNotStarted) {
		t.Errorf("ExecuteRoot after cleanup = %v, want ErrNotStarted", err)
	}
}

// failingTB records Helper, Fatalf and the cleanups registered, in place of failing the real test.
type failingTB struct {
	testing.TB
	helper   bool
	failed   bool
	cleanups int
}

func (f *failingTB) Helper()        { f.helper = true }
func (f *failingTB) Cleanup(func()) { f.cleanups++ }
func (f *failingTB) Fatalf(string, ...any) {
	f.failed = true
	runtime.Goexit()
}

func TestResetMarksItselfAHelper(t *testing.T) {
	tb := &failingTB{TB: t}
	execctxtest.Reset(tb)

	if !tb.helper {
		t.Error("Reset did not mark itself a helper")
	}
	if tb.cleanups != 1 {
		t.Errorf("cleanups = %d, want 1", tb.cleanups)
	}
}

func TestStartLeavesAStartedRootAlone(t *testing.T) {
	execctxtest.Start(t, nil)

	tb := &failingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		execctxtest.Start(tb, nil)
	}()
	<-done

	if !tb.helper {
		t.Error("Start did not mark itself a helper, so its failure is reported at its own line")
	}
	if !tb.failed || tb.cleanups != 0 {
		t.Errorf("failed = %v, cleanups = %d, want true and 0", tb.failed, tb.cleanups)
	}
	if err := execctx.ExecuteRoot(t.Context(), func(context.Context) error { return nil }); err != nil {
		t.Errorf("ExecuteRoot = %v, want the root still started", err)
	}
}
