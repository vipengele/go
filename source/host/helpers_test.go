package host

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
)

var errBoom = errors.New("boom")

// journal is the ordered log of the calls the fakes of one test receive.
type journal struct {
	mu    sync.Mutex
	calls []string
}

func (j *journal) add(call string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.calls = append(j.calls, call)
}

func (j *journal) all() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.calls)
}

// of returns the names in the calls that begin with verb, in order.
func (j *journal) of(verb string) []string {
	var names []string
	for _, c := range j.all() {
		if len(c) > len(verb) && c[:len(verb)] == verb {
			names = append(names, c[len(verb)+1:])
		}
	}
	return names
}

// fake is a Service a test drives. Unless onStart or onStop is set, Start returns nil and Stop has
// it exit with context.Canceled.
type fake struct {
	name    string
	journal *journal
	onStart func(context.Context) error
	onStop  func(context.Context) error

	once sync.Once
	done chan struct{}
	err  error
}

func (f *fake) Name() string          { return f.name }
func (f *fake) Done() <-chan struct{} { return f.done }
func (f *fake) Err() error            { return f.err }

func (f *fake) Start(ctx context.Context) error {
	f.journal.add("start " + f.name)
	if f.onStart != nil {
		return f.onStart(ctx)
	}
	return nil
}

func (f *fake) Stop(ctx context.Context) error {
	f.journal.add("stop " + f.name)
	if f.onStop != nil {
		return f.onStop(ctx)
	}
	f.exit(context.Canceled)
	return nil
}

// exit ends the fake with err, unless it has already exited.
func (f *fake) exit(err error) {
	f.once.Do(func() {
		f.err = err
		close(f.done)
	})
}

// The roles a fake can take.
type (
	fakeTask      struct{ *fake }
	fakeCompanion struct{ *fake }
	fakeOrdered   struct {
		*fake
		order int
	}
)

func (fakeTask) Completes() bool      { return true }
func (fakeCompanion) Companion() bool { return true }
func (f fakeOrdered) Order() int      { return f.order }

// bench runs members in a synctest bubble, where wait returns once every goroutine is blocked, so
// what follows it sees all the effects of what came before.
type bench struct {
	*journal
	t      *testing.T
	clock  *clocktest.Manual
	host   *Host  // set by build
	cancel func() // cancels run's context and returns once every goroutine is blocked
	result chan error
	begun  time.Time
}

// inBubble runs f as a test of its own bubble. The bubble fails the test when a goroutine is left.
func inBubble(t *testing.T, f func(t *testing.T, b *bench)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		begun := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		f(t, &bench{journal: &journal{}, t: t, clock: clocktest.New(begun), begun: begun, result: make(chan error, 1)})
	})
}

func (b *bench) fake(name string) *fake {
	return &fake{name: name, journal: b.journal, done: make(chan struct{})}
}

// newHost returns a Secondary Host with members, failing the test when an Option is rejected.
func newHost(t *testing.T, opts []Option, members ...Service) *Host {
	t.Helper()
	h, err := New(append([]Option{Secondary()}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.Add(members...)
	return h
}

// build makes the Host that members may add to before run starts it.
func (b *bench) build(opts ...Option) *Host {
	b.t.Helper()
	b.host = newHost(b.t, append([]Option{WithClock(b.clock)}, opts...))
	return b.host
}

// run builds a Host of members and starts it.
func (b *bench) run(opts []Option, members ...Service) {
	b.t.Helper()
	b.build(opts...)
	b.start(members...)
}

// start adds members to the Host built and runs it in the background, up to where they all wait.
func (b *bench) start(members ...Service) {
	b.t.Helper()
	b.host.Add(members...)
	ctx, cancel := context.WithCancel(b.t.Context())
	b.cancel = func() {
		cancel()
		synctest.Wait()
	}
	go func() {
		defer cancel()
		b.result <- b.host.Run(ctx)
	}()
	synctest.Wait()
}

// returned returns what run came to, failing the test when it is still running.
func (b *bench) returned() error {
	b.t.Helper()
	synctest.Wait()
	select {
	case err := <-b.result:
		return err
	default:
		b.t.Fatalf("still running, after %v", b.all())
		return nil
	}
}

// stillRunning fails the test when run has returned.
func (b *bench) stillRunning() {
	b.t.Helper()
	synctest.Wait()
	select {
	case err := <-b.result:
		b.t.Fatalf("returned %v, want it still running", err)
	default:
	}
}

// stoppedOnce fails the test unless every member started was stopped exactly once, in reverse.
func (b *bench) stoppedOnce() {
	b.t.Helper()
	synctest.Wait()
	want := b.of("start")
	slices.Reverse(want)
	equal(b.t, "stops", b.of("stop"), want)
}

func equal[T comparable](t *testing.T, what string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// parts returns the errors joined in err.
func parts(err error) []error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return j.Unwrap()
	}
	return nil
}

// wantErrors fails the test unless err joins exactly one error for each of targets, in order.
func wantErrors(t *testing.T, err error, targets ...error) {
	t.Helper()
	got := parts(err)
	if len(got) != len(targets) {
		t.Fatalf("error = %v, want %d joined errors", err, len(targets))
	}
	for i, target := range targets {
		if !errors.Is(got[i], target) {
			t.Errorf("error %d = %v, want %v", i, got[i], target)
		}
	}
}

// wantMessage fails the test unless err reads want.
func wantMessage(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %s", err, want)
	}
}
