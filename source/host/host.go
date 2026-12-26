package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
)

// Host runs the services, tasks, companions and Groups of a program until the last service or task
// has stopped. Build one with New. Its methods are safe for concurrent use.
//
// A default Host also sets slog's default logger and starts the root Execution context, which stays
// started after Run returns, so a process runs one. Any other is made with Secondary.
type Host struct {
	tree *tree

	// forced closes when Run is to return at once, whatever is still running.
	forced chan struct{}

	// mu guards the fields below.
	mu      sync.Mutex
	steps   []func(*Host) error
	ran     bool
	signals bool

	// configuration loads the configuration and logSetup builds the logger, each nil until
	// registered. Run takes each once, which sets the matching taken field.
	configuration      func(*Host) (any, error)
	configurationTaken bool
	logSetup           func(*Host) (*logging.Logger, error)
	logSetupTaken      bool

	// loaded is the config.Result the configuration step came to, nil without one.
	loaded any
	logger *logging.Logger
}

var (
	_ Adder = (*Host)(nil)
	_ Adder = (*Group)(nil)
)

// New returns a Host with no members. It returns the error of the first Option that rejects its
// argument.
func New(opts ...Option) (*Host, error) {
	s, err := newSettings(opts...)
	if err != nil {
		return nil, err
	}
	return &Host{
		tree:   &tree{settings: s, wake: make(chan struct{}, 1)},
		forced: make(chan struct{}),
		logger: s.logger,
	}, nil
}

// Add adds members. A nil member, a blank name and a name two members share are failures of Run.
//
// Those added before Run, or by a Configure step, start with the Host. Once it runs, members may be
// added while a Task runs, at any depth and its Start included. They are held and, once no Task is
// running, started as one batch in Order, within a start timeout of its own. A Task that is also a
// Companion does not count. A batch does not start when:
//
//   - the Host begins to stop, for whatever reason, a failed Task being one;
//   - a Task running while the batch was held panicked under PanicIsolate. The whole batch is
//     dropped, whichever Task added to it, and the other members keep running.
//
// Adding with no Task running stops the Host as a failure does, and Run returns ErrLateAdd. Adding
// to a Host that is stopping or has stopped does nothing.
func (h *Host) Add(members ...Service) { h.tree.add(members) }

// Configure adds a step for Run to call, in the order added, before it starts anything. A step adds
// members to the Host it is given, and may add further steps. The first error a step returns is
// returned by Run, which then calls no other step and starts nothing. A step added once the steps
// have run is never called, and stops the Host as a failure does.
func (h *Host) Configure(step func(*Host) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.steps = append(h.steps, step)
	h.tree.lateStep()
}

// rejectStep has Run fail with err in place of the next Configure step, for a configuration or
// logging step registered once its turn has passed. Once the steps have run it stops the Host as a
// late Configure step does. The caller holds mu.
func (h *Host) rejectStep(err error) {
	h.steps = slices.Insert(h.steps, 0, func(*Host) error { return err })
	h.tree.lateStep()
}

// Args returns the command-line arguments of the program, without its name: those of WithArgs, or
// else those of the process. The slice is a copy.
func (h *Host) Args() []string { return slices.Clone(h.tree.args) }

// LookupEnv returns the value of the environment variable name and whether it is set, through the
// function of WithLookupEnv, or else from the environment of the process.
func (h *Host) LookupEnv(name string) (string, bool) { return h.tree.lookupEnv(name) }

// Clock returns the clock of WithClock, or else the system clock.
func (h *Host) Clock() clock.Clock { return h.tree.clock }

// StartTimeout returns the start timeout of WithStartTimeout, or else the default.
func (h *Host) StartTimeout() time.Duration { return h.tree.startTimeout }

// Grace returns the grace period of WithGrace, or else the default.
func (h *Host) Grace() time.Duration { return h.tree.grace }

// Observe gives e, with the time of the Host's clock as its Time, to every Observer: those of
// WithObserver, then the members that are one. It is for a member that reports what it does itself,
// such as a reload, and calls each Observer synchronously, on the goroutine of the caller. The caller
// holds no lock that its own Observe takes, since a member that is an Observer receives e too.
func (h *Host) Observe(ctx context.Context, e Event) { h.tree.observe(ctx, e) }

// Members returns the members in the order added, each Group followed by its own. Those held to be
// started are left out until their batch starts, and those that have exited are kept.
func (h *Host) Members() []Service { return walk(h.tree.list()) }

// walk returns members, each Group followed by its own.
func walk(members []Service) []Service {
	var all []Service
	for _, s := range members {
		all = append(all, s)
		if g, ok := s.(*Group); ok {
			all = append(all, walk(g.list())...)
		}
	}
	return all
}

// Run calls the configuration step and the logging step, sets up the process unless the Host is
// Secondary, calls the Configure steps, starts the members in Order and returns once everything has
// stopped. An error of any of these is returned with no later one called and nothing started. The
// members are stopped, in the reverse of the start order and within one grace period, when one fails
// or asks for it with ErrStop, when ctx is cancelled, and when none but companions is left and no
// batch is held.
//
// To set up the process is to make the Host's logger slog's default, unless it writes through that
// default (see logging.Logger.FollowsDefault), and to start the root Execution context. Calls of the
// log package go through a logger of logging.New with no downstream handler as well. With one of
// logging.Wrap, or one with a downstream handler, they keep the output and flags they had, and each
// line is redacted by the rules of the logger on its way there.
// When the root is already started, Run returns an error wrapping execctx.ErrStarted and leaves
// slog's default as it is. When the function of WithInitialiser fails or panics, a logger that was
// made the default is taken out again, and slog's default and the output and flags of the log
// package are what they were.
//
// It returns nil when nothing failed, a cancelled ctx included. Otherwise it returns the errors
// joined: what stopped the Host, the panics isolated under PanicIsolate, then the stop problems.
// Once the grace period is spent the remaining Stops are still called, but only that of a Group is
// waited for: what any other returns is not among the errors. After a second signal (see
// UseSignals) it returns ErrInterrupted at once and leaves the members to stop on their own.
// Abandoned reports whether any work was left behind, which the errors alone do not tell.
//
// Members get the values of ctx, but run under an Execution context of their own: a child of the
// root, with no Correlation ID whatever ctx holds. With no root started it is a child of the one ctx
// holds and shares its Correlation ID. The members of a Group have one for the Group.
//
// A second call returns an error and runs nothing.
func (h *Host) Run(ctx context.Context) error {
	h.mu.Lock()
	ran := h.ran
	h.ran = true
	h.mu.Unlock()
	if ran {
		return fmt.Errorf("host: run: %w", errStarted)
	}

	loaded, err := h.loadConfiguration(ctx)
	if err != nil {
		return fmt.Errorf("host: configuration: %w", err)
	}
	if err := h.setUpLogging(); err != nil {
		return fmt.Errorf("host: logging: %w", err)
	}
	if loaded {
		h.Logger().LogAttrs(ctx, slog.LevelInfo, "configuration loaded")
	}
	if err := h.startRoot(); err != nil {
		return fmt.Errorf("host: root execution context: %w", err)
	}

	step, live, members := h.nextStep(ctx)
	for live == nil {
		if err := step(h); err != nil {
			return fmt.Errorf("host: configure: %w", err)
		}
		step, live, members = h.nextStep(ctx)
	}

	result := make(chan error, 1)
	launchCall(h.tree, result, func() error {
		return execute(live, func(ctx context.Context) error { return h.run(ctx, members) },
			execctx.WithServiceName(h.tree.serviceName))
	})
	err, ok := receive(result, h.forced)
	if !ok {
		return ErrInterrupted
	}
	return err
}

// Abandoned reports, once Run has returned, whether work it did not wait for is still going on, in
// a Group too: a Start or a Stop that has not returned, a member that started and whose Done has not
// closed, or, after a second signal, the stop of the members. Once false it stays false. The error of
// Run does not tell: a Stop called once the grace period is spent, of a member that had already
// exited, is no error even while it runs on.
func (h *Host) Abandoned() bool { return h.tree.abandoned() }

// nextStep takes the first Configure step not yet called. When there is none it begins the tree and
// returns what begin does, with live nil until then. Both happen under mu, so that a concurrent
// Configure either has its step called or finds the tree live and fails it.
func (h *Host) nextStep(ctx context.Context) (step func(*Host) error, live context.Context, members []Service) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.steps) == 0 {
		live, members = h.tree.begin(ctx)
		return nil, live, members
	}
	step, h.steps = h.steps[0], h.steps[1:]
	return step, nil, nil
}

// run runs members and the batches that follow until one fails, none but companions is left or ctx,
// which ends with the live context begin made, is done, then stops them all. It returns the errors as shutdown joins
// them.
func (h *Host) run(ctx context.Context, members []Service) error {
	e := newEngine(h.tree)
	e.wake = h.tree.wake

	up, failure := e.startWithin(ctx, members)
	for up {
		batch, ready := h.tree.release()
		switch {
		case ready:
			h.tree.observe(context.WithoutCancel(ctx), Event{Kind: EventReady})
		case len(batch) > 0:
			up, failure = e.startWithin(ctx, batch)
		case !e.working():
			up = false
		default:
			up, failure = e.next(ctx)
		}
	}
	return e.shutdown(ctx, failure)
}

// begin makes live, a child of ctx, and returns it with the members to start with. It is called
// once, when no Configure step is left and before any member starts, with the Host's mu held.
func (t *tree) begin(ctx context.Context) (context.Context, []Service) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.live, t.end = context.WithCancel(ctx)
	return t.live, slices.Clone(t.added)
}

// add takes members to start with, holds them, or fails the tree with ErrLateAdd, as Host.Add says.
func (t *tree) add(members []Service) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case len(members) == 0:
	case t.live == nil:
		t.added = append(t.added, members...)
	case t.tasks > 0:
		t.held = append(t.held, members...)
	case t.starting > 0:
		t.held = append(t.held, members...)
		t.unsure = true
	default:
		t.fail(ErrLateAdd)
	}
}

// lateStep fails the tree when the Configure steps have already run.
func (t *tree) lateStep() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.live != nil {
		t.fail(errors.New("host: configure step added after the steps have run"))
	}
}

// fail records err as why everything is to stop, unless it already is. It ends live rather than
// cancelling it with err as the cause, which every Group would report again. The caller holds mu.
func (t *tree) fail(err error) {
	if t.live.Err() == nil {
		t.late = err
		t.end()
	}
}

// list returns the members added, without those held.
func (t *tree) list() []Service {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.added)
}

// release returns the batch to start now, if any. Without one, ready reports that EventReady is
// due, which it does at most once.
func (t *tree) release() (batch []Service, ready bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tasks > 0 || t.live.Err() != nil {
		return nil, false
	}
	batch, t.held = t.held, nil
	if t.spoiled {
		batch, t.dropped = nil, true
	}
	t.spoiled = false
	if len(batch) > 0 {
		t.added = append(t.added, batch...)
		return batch, false
	}
	ready = !t.announced && !t.dropped
	t.announced = t.announced || ready
	return nil, ready
}

// taskStarting counts a member that may turn out to be a Task, as its Start is about to be called.
func (t *tree) taskStarting() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.starting++
}

// taskStarted settles what taskStarting counted, once Start has returned nil: whether the member is
// a running Task. When it is not, members added during its Start were added with no Task running.
func (t *tree) taskStarted(isTask bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.starting--
	switch {
	case isTask:
		t.tasks++
		t.unsure = false
	case t.starting == 0 && t.unsure:
		t.fail(ErrLateAdd)
	}
}

// taskExited counts a Task out and wakes the Host when it was the last. It is not called for a Task
// whose exit stops everything, which so keeps the batch held from ever starting, even while the
// failure is still on its way up from a Group.
func (t *tree) taskExited(panicked bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tasks--
	t.spoiled = t.spoiled || (panicked && len(t.held) > 0)
	if t.tasks == 0 {
		select {
		case t.wake <- struct{}{}:
		default:
		}
	}
}

// lateFailure returns the error fail recorded. Once end was called it no longer changes.
func (t *tree) lateFailure() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.late
}

// launchCall runs call in a goroutine of its own and sends what it returns on result, which has room
// for it. The call counts as going on from before launchCall returns until before result is sent, so
// whoever received the result of every call finds none going on.
func launchCall[T any](t *tree, result chan<- T, call func() T) {
	t.countCall(1)
	go func() {
		v := call()
		t.countCall(-1)
		result <- v
	}()
}

func (t *tree) countCall(delta int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls += delta
}

// memberStarted records done, the Done of a member whose Start returned nil. The goroutine of that
// Start calls it, as nobody else sees one that returns after the engine gave up on it.
func (t *tree) memberStarted(done <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running = append(t.running, done)
}

// abandoned reports whether a call of launchCall has not returned or a member that started has not
// exited. A member whose Done is nil never exits.
func (t *tree) abandoned() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls > 0 || slices.ContainsFunc(t.running, func(done <-chan struct{}) bool {
		select {
		case <-done:
			return false
		default:
			return true
		}
	})
}
