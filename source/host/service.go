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

	// Start starts the Service and returns once it is ready to do its work, or waits for something
	// outside the program before it can (see Waiting). An error, or a panic, means it failed to start.
	// ctx is cancelled when the start phase ends, so work that outlives Start must not be bound to it.
	Start(ctx context.Context) error

	// Done is closed once the Service has exited, whether Stop ended it or it ended by itself.
	Done() <-chan struct{}

	// Err reports why the Service exited, once Done is closed: nil, an error, or a *PanicError for
	// work that panicked. After Stop, context.Canceled, itself or wrapped, reports only that the
	// Service was stopped. Joined with any other error it is a failure.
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
// run says how it is doing through report, and Start returns nil at the first report:
//
//   - report(Running()) once it does its work. A service with nothing to prepare reports it first.
//   - report(Waiting(reason)) while it waits for something outside the build, such as a database that
//     is down. It lets the members after it start and the Host become ready, the health routes that
//     tell of the wait among them. Nothing limits a wait: to give up, run returns an error.
//
// It reports again whenever that changes, in either direction. Host.Status has the latest, and the
// report that repeats it changes nothing, as does one made once run has returned. report is safe for
// concurrent use and calls the Observers before it returns, so run holds no lock that an Observer
// takes. It panics for any Status but those two.
//
// A run that returns or panics before it reports is a failed start with that error, ErrServiceExited
// when it is nil. One that has reported nothing when the start timeout expires fails the start with
// ErrStartTimeout. After the first report the Service exits when run returns, with the error run
// returned or the *PanicError of its panic.
//
// The reports go to the member whose Start context the Service is started with, so a type that wraps the
// Service reports as itself. Only one Service may be started with that context: of two, the last report
// would stand for both, and hide that the other waits. A member made of several is a Group.
//
// run gets a context that carries the values of the Start context but not its cancellation or
// deadline; Stop cancels it.
func NewService(name string, run func(ctx context.Context, report func(Status)) error, opts ...ServiceOption) Service {
	if run == nil {
		run = func(context.Context, func(Status)) error { return ErrNilFunc }
	}
	return newFunc(name, run, opts)
}

// NewTask returns a Task called name whose work is run, called in a goroutine of its own with the
// context NewService says. It is running as soon as it is launched, and a run that returns nil has
// completed.
func NewTask(name string, run func(context.Context) error, opts ...ServiceOption) Task {
	return funcTask{newFunc(name, func(ctx context.Context, report func(Status)) error {
		report(Running())
		if run == nil {
			return ErrNilFunc
		}
		return run(ctx)
	}, opts)}
}

// funcTask is the Task NewTask builds.
type funcTask struct{ *funcService }

// Completes returns true.
func (funcTask) Completes() bool { return true }

// funcService is the Service NewService builds.
type funcService struct {
	name  string
	run   func(ctx context.Context, report func(Status)) error
	order int

	// reported closes at the first report, once the Host has it.
	reported     chan struct{}
	reportedOnce sync.Once

	// done closes once run has returned; err is written before it closes and read only after.
	done chan struct{}
	err  error

	// mu guards the fields below. cancel cancels the context run gets, nil until run is launched.
	// interrupted is set when Start gave up on a run that had not reported.
	mu          sync.Mutex
	started     bool
	stopped     bool
	interrupted bool
	cancel      context.CancelFunc
}

func newFunc(name string, run func(context.Context, func(Status)) error, opts []ServiceOption) *funcService {
	s := &funcService{name: name, run: run, reported: make(chan struct{}), done: make(chan struct{})}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Name returns the name the Service was built with.
func (s *funcService) Name() string { return s.name }

// Order returns the Order set by WithOrder, or 0.
func (s *funcService) Order() int { return s.order }

// Start launches run and returns nil at its first report, and otherwise why there was none: the end
// of run or of ctx. It launches nothing and returns an error when the Service was already started or
// stopped.
func (s *funcService) Start(ctx context.Context) error {
	if err := s.launch(ctx); err != nil {
		return err
	}

	select {
	case <-s.reported:
	case <-s.done:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case closed(s.reported):
		return nil
	case !closed(s.done):
		s.interrupted = true
		return ctx.Err()
	case s.err != nil:
		return s.err
	case s.stopped:
		return stoppedBeforeStart(s.name)
	default:
		return ErrServiceExited
	}
}

// launch calls run in a goroutine of its own.
func (s *funcService) launch(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return fmt.Errorf("host: %q: %w", s.name, errStarted)
	}
	s.started = true
	if s.stopped {
		return stoppedBeforeStart(s.name)
	}

	// What a member gets from its engine is its own, so a Service or Group that run starts by itself
	// neither reports as the member nor joins the Host.
	own := context.WithValue(context.WithValue(context.WithoutCancel(ctx), reportKey{}, nil), treeKey{}, nil)
	runCtx, cancel := context.WithCancel(own)
	s.cancel = cancel
	toHost := reporterOf(ctx)
	report := func(status Status) {
		if status.State != StateWaiting && status.State != StateRunning {
			panic(fmt.Sprintf("host: %q reported %q: a service reports Waiting or Running", s.name, status.State))
		}
		if closed(s.done) {
			return
		}
		toHost(status)
		s.reportedOnce.Do(func() { close(s.reported) })
	}
	go func() {
		defer cancel()
		s.err = guard(s.name, func() error { return s.run(runCtx, report) }).err
		close(s.done)
	}()
	return nil
}

// closed reports whether ch has closed.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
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
// is done first, leaving run to finish on its own. After a Start that gave up on run it returns the
// failure of run, which nothing else reports.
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.interrupted && !(outcome{err: s.err}).isContextEnd() {
		return s.err
	}
	return nil
}
