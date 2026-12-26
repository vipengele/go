package daemon

import (
	"errors"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
)

// The start timeout and grace period of a Host that is given neither.
const (
	defaultStartTimeout = 30 * time.Second
	defaultGrace        = 10 * time.Second
)

// ctxKey keys a value a test puts in a context.
type ctxKey struct{}

// subscription is a signal subscription: the channel that receives the signals.
type subscription struct{ ch chan<- os.Signal }

// settle yields until the goroutine count is back to baseline, and fails the test when a bounded
// number of yields does not get it there.
func settle(t *testing.T, baseline int) {
	t.Helper()
	for range 1_000_000 {
		if runtime.NumGoroutine() <= baseline {
			return
		}
		runtime.Gosched()
	}
	t.Errorf("%d goroutines remain, want at most %d", runtime.NumGoroutine(), baseline)
}

// joined returns the errors Run joined, in order.
func joined(t *testing.T, err error) []error {
	t.Helper()
	j, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("Run returned %v (%T), want an errors.Join result", err, err)
	}
	return j.Unwrap()
}

// checkOrder fails the test unless got, the order of what, is want.
func checkOrder(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s order = %v, want %v", what, got, want)
	}
}

func lockIdentity() spec.Identity {
	return spec.Identity{
		Name:      "demo",
		Owner:     "vipengele",
		Repo:      "demo",
		EnvPrefix: "DEMO",
		DirName:   "demo",
	}
}

// lockHeld reports nil when another holder has the instance lock of opts, and otherwise why not.
// It is safe to call from any goroutine.
func lockHeld(opts paths.Options) error {
	in, err := AcquireInstance(lockIdentity(), opts)
	if err == nil {
		in.Release()
		return errors.New("instance lock is free")
	}
	if !errors.Is(err, ErrAlreadyRunning) {
		return err
	}
	return nil
}

// checkHeldIn reports, from any goroutine, a lock that is not held while what happens.
func checkHeldIn(t *testing.T, opts paths.Options, what string) {
	t.Helper()
	if err := lockHeld(opts); err != nil {
		t.Errorf("%s: %v, want the instance lock held", what, err)
	}
}

// checkFree fails the test unless a fresh AcquireInstance succeeds.
func checkFree(t *testing.T, opts paths.Options) {
	t.Helper()
	in, err := AcquireInstance(lockIdentity(), opts)
	if err != nil {
		t.Fatalf("AcquireInstance after Run: %v, want the instance lock free", err)
	}
	in.Release()
}
