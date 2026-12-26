package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver/health"
)

// hosted is a host.Service a test drives. Unless onStart or onStop is set, Start returns nil and Stop
// has it exit with nil.
type hosted struct {
	name    string
	onStart func(context.Context) error
	onStop  func(context.Context) error

	mu    sync.Mutex
	calls []string

	once sync.Once
	done chan struct{}
	err  error
}

func newHosted(name string) *hosted { return &hosted{name: name, done: make(chan struct{})} }

func (m *hosted) Name() string          { return m.name }
func (m *hosted) Done() <-chan struct{} { return m.done }
func (m *hosted) Err() error            { return m.err }

func (m *hosted) Start(ctx context.Context) error {
	m.called("start")
	if m.onStart != nil {
		return m.onStart(ctx)
	}
	return nil
}

func (m *hosted) Stop(ctx context.Context) error {
	m.called("stop")
	if m.onStop != nil {
		return m.onStop(ctx)
	}
	m.exit(nil)
	return nil
}

func (m *hosted) called(method string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, method)
}

// checkCalls fails the test unless Start and Stop were called as want says, in order.
func (m *hosted) checkCalls(t *testing.T, want ...string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.Equal(m.calls, want) {
		t.Errorf("calls of %q = %v, want %v", m.name, m.calls, want)
	}
}

// exit ends the member with err, unless it has already exited.
func (m *hosted) exit(err error) {
	m.once.Do(func() {
		m.err = err
		close(m.done)
	})
}

// holdStop has Stop close stopping, then wait for release before the member exits.
func (m *hosted) holdStop() (stopping <-chan struct{}, release chan<- struct{}) {
	called, released := make(chan struct{}), make(chan struct{})
	m.onStop = func(context.Context) error {
		close(called)
		<-released
		m.exit(nil)
		return nil
	}
	return called, released
}

// newTestHost returns a Secondary Host with opts.
func newTestHost(t *testing.T, opts ...host.Option) *host.Host {
	t.Helper()
	h, err := host.New(append([]host.Option{host.Secondary()}, opts...)...)
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	return h
}

// hostRun is a Run of a Host in the background.
type hostRun struct {
	cancel context.CancelFunc
	result chan error
}

func runHost(t *testing.T, h *host.Host) *hostRun {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r := &hostRun{cancel: cancel, result: make(chan error, 1)}
	go func() { r.result <- h.Run(ctx) }()
	return r
}

// wait returns what Run returned.
func (r *hostRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.result:
		return err
	case <-time.After(time.Minute):
		t.Fatal("Run did not return")
		return nil
	}
}

// check fails the test unless Run returns an error matching want, or nil when want is nil.
func (r *hostRun) check(t *testing.T, want error) {
	t.Helper()
	if err := r.wait(t); !errors.Is(err, want) {
		t.Errorf("Run = %v, want %v", err, want)
	}
}

func TestUseInstanceLockHoldsTheLockFromFirstStartUntilLastStop(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name  string
		setup func(b *hosted)
		end   func(r *hostRun, b *hosted)
		want  error
	}{
		{name: "clean stop", end: func(r *hostRun, _ *hosted) { r.cancel() }},
		{
			name:  "start failure",
			setup: func(b *hosted) { b.onStart = func(context.Context) error { return boom } },
			want:  boom,
		},
		{
			name: "start timeout",
			setup: func(b *hosted) {
				b.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
			},
			want: host.ErrStartTimeout,
		},
		{name: "failure", end: func(_ *hostRun, b *hosted) { b.exit(boom) }, want: boom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts := paths.Options{RuntimeDir: t.TempDir()}
				h := newTestHost(t)
				a, b := newHosted("a"), newHosted("b")
				a.onStart = func(context.Context) error { checkHeldIn(t, opts, "in the first Start"); return nil }
				a.onStop = func(context.Context) error {
					checkHeldIn(t, opts, "in the last Stop")
					a.exit(nil)
					return nil
				}
				if tt.setup != nil {
					tt.setup(b)
				}
				h.Add(a, b)
				UseInstanceLock(h, lockIdentity(), opts)
				r := runHost(t, h)
				synctest.Wait()
				if tt.end != nil {
					checkHeldIn(t, opts, "while the members run")
					tt.end(r, b)
				}
				r.check(t, tt.want)
				a.checkCalls(t, "start", "stop")
				b.checkCalls(t, "start", "stop")
				checkFree(t, opts)
			})
		})
	}
}

func TestUseInstanceLockHeldStartsNothing(t *testing.T) {
	opts := paths.Options{RuntimeDir: t.TempDir()}
	holder, err := AcquireInstance(lockIdentity(), opts)
	if err != nil {
		t.Fatalf("AcquireInstance: %v", err)
	}
	defer holder.Release()

	h, a := newTestHost(t), newHosted("a")
	h.Add(a)
	UseInstanceLock(h, lockIdentity(), opts)
	err = runHost(t, h).wait(t)
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("Run = %v, want %v", err, ErrAlreadyRunning)
	}
	var are *AlreadyRunningError
	if !errors.As(err, &are) {
		t.Fatalf("Run error %v holds no *AlreadyRunningError", err)
	}
	if are.Path != holder.Path() {
		t.Errorf("Path = %q, want %q", are.Path, holder.Path())
	}
	a.checkCalls(t)
	checkHeldIn(t, opts, "after a Run that could not take it")
}

func TestUseInstanceLockKeepsNothingRunning(t *testing.T) {
	opts := paths.Options{RuntimeDir: t.TempDir()}
	h := newTestHost(t)
	h.Add(host.NewTask("work", func(context.Context) error { return nil }))
	UseInstanceLock(h, lockIdentity(), opts)
	runHost(t, h).check(t, nil)
	checkFree(t, opts)
}

func TestUseInstanceLockAnInvalidIdentityIsAStartFailure(t *testing.T) {
	id := lockIdentity()
	id.DirName = ""
	h := newTestHost(t)
	UseInstanceLock(h, id, paths.Options{RuntimeDir: t.TempDir()})
	m := newHosted("a")
	m.onStart = func(context.Context) error { t.Error("a member started"); return nil }
	h.Add(m)

	err := runHost(t, h).wait(t)
	if want := id.Validate().Error(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Run = %v, want it to carry the identity's problem %q", err, want)
	}
}

// A Host with nothing but what a Use function adds stops by itself: none of it keeps a Host running.
func TestUsedCompanionsKeepNothingRunning(t *testing.T) {
	tests := map[string]func(t *testing.T, h *host.Host){
		"UseHealth": func(_ *testing.T, h *host.Host) { UseHealth(h, health.New()) },
		"UseInstanceLock": func(t *testing.T, h *host.Host) {
			UseInstanceLock(h, lockIdentity(), paths.Options{RuntimeDir: t.TempDir()})
		},
		"UseLifecycleLog":   func(_ *testing.T, h *host.Host) { UseLifecycleLog(h) },
		"UseReload":         func(_ *testing.T, h *host.Host) { UseReload(h, seven) },
		"UseSystemd":        func(_ *testing.T, h *host.Host) { UseSystemd(h) },
		"UseUpdateGuard":    func(_ *testing.T, h *host.Host) { UseUpdateGuard(h, newFakeGuard(nil)) },
		"UseWindowsService": func(_ *testing.T, h *host.Host) { UseWindowsService(h) },
	}
	for name, use := range tests {
		t.Run(name, func(t *testing.T) {
			h := newTestHost(t, host.WithLookupEnv(sdEnv{}.lookup))
			use(t, h)
			runHost(t, h).check(t, nil)
		})
	}
}

func TestTheLockCompanionTakesNoLockOnceStopped(t *testing.T) {
	opts := paths.Options{RuntimeDir: t.TempDir()}
	l := &lockCompanion{Service: idle("lock"), id: lockIdentity(), opts: opts}
	if err := l.Stop(t.Context()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if err := l.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want one wrapping %v", err, context.Canceled)
	}
	checkFree(t, opts)
}

func TestCompanionOrders(t *testing.T) {
	got := []int{orderWindowsService, orderInstanceLock, orderReload, orderUpdateBoot, orderHealth, orderSystemd, orderUpdateConfirm}
	first := host.OrderFirst
	if want := []int{first, first, first + 1, first + 2, first + 3, first + 4, host.OrderLast}; !slices.Equal(got, want) {
		t.Errorf("orders = %d, want %d", got, want)
	}
}

// reporting is a Service of host.NewService that reports what its test sends on report, and fails
// with what it sends on fail.
type reporting struct {
	host.Service
	report chan host.Status
	fail   chan error
}

func newReporting(name string) *reporting {
	m := &reporting{report: make(chan host.Status), fail: make(chan error)}
	m.Service = host.NewService(name, func(ctx context.Context, report func(host.Status)) error {
		for {
			select {
			case s := <-m.report:
				report(s)
			case err := <-m.fail:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	return m
}
