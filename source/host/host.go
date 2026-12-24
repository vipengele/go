package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// Host runs the services, tasks, companions and Groups of a program until the last service or task
// has stopped. Build one with New. Its methods are safe for concurrent use.
type Host struct {
	tree *tree

	// forced closes when Run is to return at once, whatever is still running.
	forced chan struct{}

	// mu guards the fields below.
	mu      sync.Mutex
	steps   []func(*Host) error
	ran     bool
	signals bool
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

// Run calls the Configure steps, starts the members in Order and returns once everything has
// stopped. The members are stopped, in the reverse of the start order and within one grace period,
// when one fails or asks for it with ErrStop, when ctx is cancelled, and when none but companions
// is left and no batch is held.
//
// It returns nil when nothing failed, a cancelled ctx included. Otherwise it returns the errors
// joined: what stopped the Host, the panics isolated under PanicIsolate, then the stop problems.
// Once the grace period is spent the remaining Stops are still called, but only that of a Group is
// waited for: what any other returns is not among the errors. After a second signal (see
// UseSignals) it returns ErrInterrupted at once and leaves the members to stop on their own.
//
// Members get the values of ctx. A second call returns an error and runs nothing.
func (h *Host) Run(ctx context.Context) error {
	h.mu.Lock()
	ran := h.ran
	h.ran = true
	h.mu.Unlock()
	if ran {
		return fmt.Errorf("host: run: %w", errStarted)
	}

	step, live, members := h.nextStep(ctx)
	for live == nil {
		if err := step(h); err != nil {
			return fmt.Errorf("host: configure: %w", err)
		}
		step, live, members = h.nextStep(ctx)
	}

	result := make(chan error, 1)
	go func() { result <- h.run(live, members) }()
	err, ok := receive(result, h.forced)
	if !ok {
		return ErrInterrupted
	}
	return err
}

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
// the live context begin made, is done, then stops them all. It returns the errors as shutdown joins
// them.
func (h *Host) run(ctx context.Context, members []Service) error {
	e := newEngine(h.tree)
	e.wake = h.tree.wake

	up, failure := e.startWithin(ctx, members)
	for up {
		batch, ready := h.tree.release()
		switch {
		case len(batch) > 0:
			up, failure = e.startWithin(ctx, batch)
		case ready:
			h.tree.observe(context.WithoutCancel(ctx), Event{Kind: EventReady})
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
	if t.spoiled && len(batch) > 0 {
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
