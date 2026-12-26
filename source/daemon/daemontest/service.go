package daemontest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"go.vipengele.org/host"
)

var _ host.Service = (*Service)(nil)

// Service is a scripted [host.Service]. By default Start returns nil at once, the Service then runs
// until [Service.Fail] or Stop ends it, and Stop ends it cleanly, with an error wrapping
// context.Canceled. A [ServiceOption] makes Start fail or hang, or Stop fail or ignore its context.
// A Service is safe for concurrent use.
//
// A Service has an Order method, returning 0 unless the [Order] option sets another, which is what
// the Host takes for a Service without one.
type Service struct {
	name  string
	order int

	startErr   error
	hangStart  bool
	stopErr    error
	ignoreStop bool

	// release is closed by Release and frees every hang.
	release     chan struct{}
	releaseOnce sync.Once

	started     chan struct{}
	startedOnce sync.Once
	stopped     chan struct{}
	stoppedOnce sync.Once

	done chan struct{}

	// mu guards the fields below.
	mu     sync.Mutex
	exited bool
	err    error
	calls  []string
}

// ServiceOption scripts a [Service].
type ServiceOption func(*Service)

// NewService returns a Service named name, scripted by opts. The test's cleanup calls
// [Service.Release], so no hang outlives the test.
func NewService(t testing.TB, name string, opts ...ServiceOption) *Service {
	t.Helper()
	s := &Service{
		name:    name,
		release: make(chan struct{}),
		started: make(chan struct{}),
		stopped: make(chan struct{}),
		done:    make(chan struct{}),
	}
	for _, opt := range opts {
		opt(s)
	}
	t.Cleanup(s.Release)
	return s
}

// FailStart makes Start return err.
func FailStart(err error) ServiceOption {
	return func(s *Service) { s.startErr = err }
}

// HangStart makes Start block until its context ends, returning the context's error, or until
// [Service.Release], returning nil, so the Service then counts as started.
func HangStart() ServiceOption {
	return func(s *Service) { s.hangStart = true }
}

// IgnoreStop makes Stop block, ignoring its context, until [Service.Release]. The Service's Done does
// not close before then. Once released, Stop returns nil and the Service exits cleanly.
func IgnoreStop() ServiceOption {
	return func(s *Service) { s.ignoreStop = true }
}

// StopErr makes Stop return err. The Service exits cleanly all the same.
func StopErr(err error) ServiceOption {
	return func(s *Service) { s.stopErr = err }
}

// Order sets the Service's Order to n.
func Order(n int) ServiceOption {
	return func(s *Service) { s.order = n }
}

// Name returns the name the Service was made with.
func (s *Service) Name() string { return s.name }

// Order returns the Service's place in the start order, 0 unless the [Order] option sets it.
func (s *Service) Order() int { return s.order }

// Start records the call, then fails, hangs or returns nil as the Service is scripted.
func (s *Service) Start(ctx context.Context) error {
	s.record("start")
	if s.startErr != nil {
		return s.startErr
	}
	if s.hangStart {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.release:
		}
	}
	s.startedOnce.Do(func() { close(s.started) })
	return nil
}

// Stop records the call and closes the channel [Service.Stopped] returns, then ends the Service and
// returns the scripted error. With [IgnoreStop] it first blocks until [Service.Release].
func (s *Service) Stop(context.Context) error {
	s.record("stop")
	s.stoppedOnce.Do(func() { close(s.stopped) })
	if s.ignoreStop {
		<-s.release
	}
	s.exit(fmt.Errorf("daemontest: %q stopped: %w", s.name, context.Canceled))
	return s.stopErr
}

// Done is closed once the Service has exited.
func (s *Service) Done() <-chan struct{} { return s.done }

// Err returns why the Service exited.
func (s *Service) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Fail ends the Service by itself with err, which [Service.Err] then returns. Fail with
// [daemon.ErrRestartRequired] asks for a restart. It does nothing once the Service has exited.
func (s *Service) Fail(err error) { s.exit(err) }

// Started is closed once Start has returned nil.
func (s *Service) Started() <-chan struct{} { return s.started }

// Stopped is closed as soon as Stop is called, before it returns, so it reports a Stop that
// [IgnoreStop] holds.
func (s *Service) Stopped() <-chan struct{} { return s.stopped }

// Calls returns the names of the calls the Service has received, "start" and "stop", in order.
func (s *Service) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Release frees every hang: a [HangStart] Start returns nil and an [IgnoreStop] Stop returns. It is
// safe to call more than once.
func (s *Service) Release() {
	s.releaseOnce.Do(func() { close(s.release) })
}

func (s *Service) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

// exit ends the Service with err unless it has already exited.
func (s *Service) exit(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exited {
		return
	}
	s.exited = true
	s.err = err
	close(s.done)
}
