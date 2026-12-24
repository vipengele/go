package host

import (
	"context"
	"fmt"
	"math"
	"sync"
)

// Service is something that runs until it is told to stop. Exiting by itself is a failure:
// ErrServiceExited when Err is nil. It knows nothing of the members beside it.
type Service interface {
	// Name identifies the Service in errors and events. It is not blank and is unique in the Group
	// or Host that holds the Service.
	Name() string

	// Start starts the Service and returns once it is ready to do its work. An error, or a panic,
	// means it failed to start. ctx is cancelled when the start phase ends, so work that outlives
	// Start must not be bound to it.
	Start(ctx context.Context) error

	// Done is closed once the Service has exited, whether Stop ended it or it ended by itself.
	Done() <-chan struct{}

	// Err reports why the Service exited, once Done is closed: nil, an error, or a *PanicError for
	// work that panicked. After Stop, an error wrapping context.Canceled reports only that the
	// Service was stopped.
	Err() error

	// Stop asks the Service to exit and returns once it has released everything it holds, or ctx
	// expires. It is called exactly once on every Service whose Start was called, including one
	// whose Start failed, panicked or has not returned, and one that has already exited.
	Stop(ctx context.Context) error
}

// Task is a Service that may complete.
type Task interface {
	Service

	// Completes reports whether a nil exit is success. It is read once Start has returned.
	Completes() bool
}

// Companion is a Service that supports the others, as signal handling or an instance lock does.
// It exits by the same rule as any Service, so one with nothing to do stays idle until stopped.
type Companion interface {
	Service

	// Companion reports whether the Service is one that never keeps the program running: when only
	// companions are left, they are stopped. It is read once Start has returned.
	Companion() bool
}

// Ordered is the optional interface that places a Service among the members beside it. They start
// in ascending Order and stop in the reverse of the order they started in. A Service without it
// has Order 0, and equal Orders start in the order added.
type Ordered interface {
	Order() int
}

const (
	// OrderFirst starts a member before, and stops it after, those of any other Order.
	OrderFirst = math.MinInt

	// OrderLast starts a member after, and stops it before, those of any other Order.
	OrderLast = math.MaxInt
)

// orderOf returns s's Order, or 0 when s has none.
func orderOf(s Service) int {
	if o, ok := s.(Ordered); ok {
		return o.Order()
	}
	return 0
}

// completes reports whether a nil exit of s is success.
func completes(s Service) bool {
	t, ok := s.(Task)
	return ok && t.Completes()
}

// isCompanion reports whether s never keeps the program running.
func isCompanion(s Service) bool {
	c, ok := s.(Companion)
	return ok && c.Companion()
}

// ServiceOption configures a Service or Task built by NewService or NewTask.
type ServiceOption func(*funcService)

// WithOrder sets the Order of the Service or Task. The default is 0.
func WithOrder(order int) ServiceOption {
	return func(s *funcService) { s.order = order }
}

// NewService returns a Service called name whose work is run, called in a goroutine of its own.
//
// Start launches that goroutine and returns at once. run gets a context that carries the values of
// the Start context but not its cancellation or deadline; Stop cancels it. The Service exits when
// run returns, with the error run returned or the *PanicError of its panic.
func NewService(name string, run func(context.Context) error, opts ...ServiceOption) Service {
	return newFunc(name, run, opts)
}

// NewTask returns a Task called name whose work is run, launched and stopped as NewService says.
// A run that returns nil has completed.
func NewTask(name string, run func(context.Context) error, opts ...ServiceOption) Task {
	return funcTask{newFunc(name, run, opts)}
}

// funcTask is the Task NewTask builds.
type funcTask struct{ *funcService }

// Completes returns true.
func (funcTask) Completes() bool { return true }

// funcService is the Service NewService builds.
type funcService struct {
	name  string
	run   func(context.Context) error
	order int

	// done closes once run has returned; err is written before it closes and read only after.
	done chan struct{}
	err  error

	// mu guards the fields below. cancel cancels the context run gets, nil until run is launched.
	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
}

func newFunc(name string, run func(context.Context) error, opts []ServiceOption) *funcService {
	s := &funcService{name: name, run: run, done: make(chan struct{})}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Name returns the name the Service was built with.
func (s *funcService) Name() string { return s.name }

// Order returns the Order set by WithOrder, or 0.
func (s *funcService) Order() int { return s.order }

// Start launches run and returns nil. It launches nothing and returns an error when the Service
// was already started or stopped.
func (s *funcService) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return fmt.Errorf("host: %q: %w", s.name, errStarted)
	}
	s.started = true
	if s.stopped {
		return stoppedBeforeStart(s.name)
	}

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel = cancel
	go func() {
		defer cancel()
		s.err = ErrNilFunc
		if s.run != nil {
			s.err = guard(s.name, func() error { return s.run(runCtx) }).err
		}
		close(s.done)
	}()
	return nil
}

// Done is closed once run has returned.
func (s *funcService) Done() <-chan struct{} { return s.done }

// Err returns why run ended, and nil while it has not.
func (s *funcService) Err() error {
	select {
	case <-s.done:
		return s.err
	default:
		return nil
	}
}

// Stop cancels the context run gets and waits for run to return. It returns ctx's error when ctx
// is done first, leaving run to finish on its own.
func (s *funcService) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}

	cancel()
	if _, ok := receive(s.done, ctx.Done()); !ok {
		return ctx.Err()
	}
	return nil
}
