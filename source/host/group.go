package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"go.vipengele.org/commons/execctx"
)

// Adder is what members are added to.
type Adder interface {
	Add(members ...Service)
}

// Group is members started in order, stopped in reverse and treated as one Service. Build one with
// NewGroup.
//
// It is a Task when every member completes, its companions aside, and a Companion when all its
// members are companions. It shares its parent's start deadline and grace period, and the panic
// policy, clock and observers of the whole tree.
//
// Its members run, from Start to Stop, under one Execution context made as Host.Run says. Its service
// name is the Group's name when execctx.ValidServiceName accepts it, and otherwise the one around it.
//
// A member that fails ends the Group with that error: Done closes while the other members keep
// running until Stop, which stops them in the Group's turn and within the parent's grace period.
// Likewise a Group whose last service or task has completed closes Done, and its companions run on
// until Stop. A companion that fails after the work has completed stops everything, and Stop returns
// its failure.
type Group struct {
	name string

	// done closes once the Group has ended; err is written before it closes and read only after.
	done chan struct{}
	err  error

	// settled closes once neither Start nor watch uses engine any more, so Stop may.
	settled chan struct{}
	engine  *engine

	// node holds the execution context of the members, which closeNode closes. Start sets both before
	// settled closes.
	node      context.Context
	closeNode func()

	// failure is what Start returned or Err reports. It is written before settled closes and read
	// only after.
	failure error

	// companionFailure is the failure of a companion after the work has completed, which Err does not
	// report. It is written before settled closes and read only after.
	companionFailure error

	// mu guards the fields below.
	mu      sync.Mutex
	members []Service
	started bool
	stopped bool
	// late is the failure of the first Add after Start.
	late error
	// cancel ends Start's wait and watch with the given cause; it is nil until Start is called.
	cancel context.CancelCauseFunc
}

// NewGroup returns a Group called name of members. A nil member, a blank name and a name two
// members share are start failures, found before any member starts.
func NewGroup(name string, members ...Service) *Group {
	return &Group{
		name:    name,
		members: slices.Clone(members),
		done:    make(chan struct{}),
		settled: make(chan struct{}),
	}
}

// Add adds members to a Group that has not started. Adding to a started Group fails it with
// ErrGroupStarted and starts none of members. When the Group has already ended, everything is
// stopped and Stop returns that error. Adding to a stopped Group does nothing.
func (g *Group) Add(members ...Service) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case len(members) == 0 || g.stopped:
	case !g.started:
		g.members = append(g.members, members...)
	case g.late == nil:
		g.late = fmt.Errorf("host: group %q: %w", g.name, ErrGroupStarted)
		g.cancel(&halt{g.late})
		select {
		case <-g.done:
			g.stopAll(g.late)
		default:
		}
	}
}

// stopAll ends the tree's live context, for a problem, nil when it is none, that no exit of the Group reports, as Done has
// closed without it: a late, or a companion that ended after the work. The problem stops nothing by
// itself and is left for Stop to return. A Group started by itself has nothing around it to stop. It
// is called once done is closed, which is what makes engine safe to read from Add.
func (g *Group) stopAll(problem error) {
	if t := g.engine.tree; t.end != nil {
		t.stopFor(problem)
	}
}

// Name returns the name given to NewGroup.
func (g *Group) Name() string { return g.name }

// Completes reports whether every member completes, leaving companions out. It is true for a Group
// with no members, which completes as it starts, and false for one of companions alone.
func (g *Group) Completes() bool {
	members := g.list()
	work := slices.DeleteFunc(slices.Clone(members), isCompanion)
	if len(work) == 0 {
		return len(members) == 0
	}
	return !slices.ContainsFunc(work, func(s Service) bool { return !completes(s) })
}

// Companion reports whether the Group has members and all of them are companions.
func (g *Group) Companion() bool {
	members := g.list()
	return len(members) > 0 && !slices.ContainsFunc(members, func(s Service) bool { return !isCompanion(s) })
}

// list returns the members in the order added.
func (g *Group) list() []Service {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.members)
}

// Start starts the members in order, within ctx, and returns once every one is ready. It returns
// the failure of the first that fails, or that exits when it should not, and starts no other; Stop
// then stops those it started.
func (g *Group) Start(ctx context.Context) error {
	startCtx, cancelStart := context.WithCancelCause(ctx)
	defer cancelStart(nil)
	t := treeOf(ctx)
	watchCtx, members, err := g.begin(t.live, cancelStart)
	if err != nil {
		return err
	}

	g.engine = newEngine(t)
	g.node, g.closeNode = openNode(ctx,
		execctx.WithServiceName(execctx.ServiceName(ctx)), execctx.WithServiceName(g.name))
	complete, failure := g.engine.start(nodeContext{startCtx, g.node}, members)
	if !complete {
		if failure == nil {
			failure = fmt.Errorf("host: group %q: start interrupted: %w", g.name, startCtx.Err())
		}
		g.failure = failure
		close(g.settled)
		return failure
	}
	go g.watch(nodeContext{watchCtx, g.node}, g.Companion())
	return nil
}

// begin marks the Group started and returns the context of watch, a child of live, and the members to
// start. From then on cancel ends that context and, through cancelStart, Start's wait. It returns an
// error when the Group was already started or stopped.
func (g *Group) begin(live context.Context, cancelStart context.CancelCauseFunc) (context.Context, []Service, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started {
		return nil, nil, fmt.Errorf("host: group %q: %w", g.name, errStarted)
	}
	g.started = true
	if g.stopped {
		return nil, nil, stoppedBeforeStart(g.name)
	}
	watchCtx, cancelWatch := context.WithCancelCause(live)
	g.cancel = func(cause error) {
		cancelStart(cause)
		cancelWatch(cause)
	}
	return watchCtx, slices.Clone(g.members), nil
}

// watch handles the exits of the members until one fails, no work is left or ctx is done, because
// everything is stopping or Stop was called; the exits after that are Stop's to report. A Group of
// companions has no work to run out of and stays until then. In any other, once no work is left, it
// closes Done and handles the exits of the companions until one fails or ctx is done.
func (g *Group) watch(ctx context.Context, companions bool) {
	defer close(g.settled)
	for companions || g.engine.working() {
		running, failure := g.engine.next(ctx)
		if running {
			continue
		}
		if failure != nil {
			g.end(failure)
		}
		return
	}
	g.end(errors.Join(g.engine.takeIsolated()...))

	up, failure := true, error(nil)
	for up {
		up, failure = g.engine.next(ctx)
	}
	if failure != nil {
		g.companionFailed(failure)
	}
}

// companionFailed stops everything because of failure, which next returned once the work had
// completed, and keeps it for Stop unless it is a request to stop. A late is Add's and end's to
// handle.
func (g *Group) companionFailed(failure error) {
	g.mu.Lock()
	late := g.late
	g.mu.Unlock()
	if late != nil && errors.Is(failure, late) {
		return
	}
	if !(outcome{err: failure}).isStop() {
		g.companionFailure = failure
	}
	g.stopAll(g.companionFailure)
}

// end closes Done with err. An Add that came too late for watch to see is in late but not in err. It
// holds mu so that every Add either is seen here or finds Done closed.
func (g *Group) end(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.err, g.failure = err, err
	close(g.done)
	if g.late != nil && !errors.Is(err, g.late) {
		g.stopAll(g.late)
	}
}

// Done is closed once the Group has completed, failed or been stopped.
func (g *Group) Done() <-chan struct{} { return g.done }

// Err returns, once Done is closed, the failure that ended the Group or the panics isolated under
// PanicIsolate in one whose members have all exited, and nil otherwise.
func (g *Group) Err() error {
	select {
	case <-g.done:
		return g.err
	default:
		return nil
	}
}

// Stop stops every member whose Start was called, in the reverse of the order they started in and
// all within ctx, and returns their problems joined: the failure of a companion after the work had
// completed, the panics isolated and not reported by Err, then each stop problem in stop order. Once
// ctx is done it still calls each Stop, but waits only for that of a member that is a Group, and what
// any other returns is not reported.
func (g *Group) Stop(ctx context.Context) error {
	cancel, late := g.markStopped()
	if cancel == nil {
		return nil
	}

	cancel(nil)
	<-g.settled
	defer g.closeNode()
	var errs []error
	if late != nil && !errors.Is(g.failure, late) {
		errs = append(errs, late)
	}
	if g.companionFailure != nil {
		errs = append(errs, g.companionFailure)
	}
	errs = append(errs, g.engine.stop(nodeContext{ctx, g.node})...)
	select {
	case <-g.done:
	default:
		close(g.done)
	}
	return errors.Join(errs...)
}

// markStopped marks the Group stopped and returns its cancel and late. cancel is nil when Stop has
// nothing to do: Start was never called, or the Group was stopped before.
func (g *Group) markStopped() (cancel context.CancelCauseFunc, late error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return nil, nil
	}
	g.stopped = true
	return g.cancel, g.late
}
