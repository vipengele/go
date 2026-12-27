package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.vipengele.org/commons/clock"
)

// engine starts members, handles their exits and stops them. A Group has one, and so does the
// whole tree. One goroutine at a time uses it; only exits, quit and wake are shared with others.
//
// Its owner calls start, once for each batch of members, then next for as long as it wants the
// members to run, and at last stop, whatever start and next returned. A Host, which owns the
// outermost engine, calls begin on the tree first.
type engine struct {
	tree *tree

	// runs is every member whose Start was called, in start order.
	runs []*launched

	// exits receives each member whose Done closes, until quit closes. A member is on it at most
	// once, and stays in the running state until exit has dealt with it.
	exits chan *launched
	quit  chan struct{}

	// wake makes next return for its owner to look again at what the whole tree has left to do. It
	// is nil, and never does, in a Group.
	wake <-chan struct{}
}

func newEngine(t *tree) *engine {
	return &engine{tree: t, exits: make(chan *launched), quit: make(chan struct{})}
}

// startState is how far a member's Start got.
type startState int

const (
	// starting is a Start that has not returned.
	starting startState = iota
	// running is a Start that returned nil: the member runs until Done closes.
	running
	// failed is a Start that returned an error or panicked: the member never ran.
	failed
)

// launched is one member of an engine. Its fields other than result are the engine's owner's.
type launched struct {
	service Service
	name    string
	state   startState

	// status is what the tree keeps of the member, nil until its Start is about to be called.
	status *MemberStatus

	// group is set for a *Group, whose Start and Stop return by themselves once their context is
	// done. Waiting for that return, rather than for the context, keeps the errors that name the
	// member at fault and has every Stop in the Group called.
	group bool

	// result receives what Start came to. Its capacity of one means the Start goroutine never
	// blocks on it, even once nobody listens.
	result chan outcome

	// done, completes and companion are read from the member once it is running.
	done      <-chan struct{}
	completes bool
	companion bool

	// mayBeTask is set for a member that is a Task as far as its type tells, and task, once it is
	// running, for one that is and is no companion. A Group is neither: its members are.
	mayBeTask bool
	task      bool

	// exited is set once exit has dealt with the member's exit.
	exited bool

	// isolated is the *PanicError of a panic exit under PanicIsolate.
	isolated error
}

// run records that Start returned nil. A Group's members are fixed by then, so what it reports of
// itself no longer changes.
func (l *launched) run() {
	l.state = running
	l.done = l.service.Done()
	l.completes, l.companion = completes(l.service), isCompanion(l.service)
	l.task = l.mayBeTask && l.completes && !l.companion
}

// expiry returns the channel that ends a wait for the member under ctx: nil, which never does, for
// a Group.
func (l *launched) expiry(ctx context.Context) <-chan struct{} {
	if l.group {
		return nil
	}
	return ctx.Done()
}

// wrap names the member in an error outcome. A panic, which already names it, is returned as is.
func (l *launched) wrap(o outcome) error {
	if o.isPanic() {
		return o.err
	}
	return fmt.Errorf("host: %q: %w", l.name, o.err)
}

// receive returns the next value of ch, or false when expired closes first. When both are ready it
// takes the value.
func receive[T any](ch <-chan T, expired <-chan struct{}) (T, bool) {
	select {
	case v := <-ch:
		return v, true
	case <-expired:
	}
	select {
	case v := <-ch:
		return v, true
	default:
		var zero T
		return zero, false
	}
}

// startWithin is start bounded by the start timeout.
func (e *engine) startWithin(ctx context.Context, members []Service) (complete bool, failure error) {
	ctx, cancel := withDeadline(e.tree.clock, ctx, e.tree.startTimeout, &halt{ErrStartTimeout})
	defer cancel()
	return e.start(ctx, members)
}

// shutdown ends the tree's live context, then stops every member within one grace period, which the
// cancellation of ctx does not shorten. It returns, joined, the failure the tree recorded, failure,
// the panics isolated in start order, then the stop problems in stop order. A failure that is a
// request to stop is dropped.
func (e *engine) shutdown(ctx context.Context, failure error) error {
	e.tree.end()
	late, groupProblem := e.tree.lateFailure()
	ctx, cancel := withDeadline(e.tree.clock, context.WithoutCancel(ctx), e.tree.grace, context.DeadlineExceeded)
	defer cancel()
	if (outcome{err: failure}).isStop() {
		failure = nil
	}
	e.tree.observe(ctx, Event{Kind: EventStopping, Err: errors.Join(late, failure, groupProblem)})
	return errors.Join(append([]error{late, failure}, e.stop(ctx)...)...)
}

// admit checks members and returns them in start order. It rejects a nil member, a blank name and
// a name the engine already runs.
func (e *engine) admit(members []Service) ([]*launched, error) {
	seen := make(map[string]bool)
	for _, l := range e.runs {
		seen[l.name] = true
	}
	batch := make([]*launched, 0, len(members))
	for i, s := range members {
		if s == nil {
			return nil, fmt.Errorf("host: member %d is nil", i)
		}
		name := s.Name()
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("host: member %d has a blank name", i)
		}
		if seen[name] {
			return nil, fmt.Errorf("host: two members share the name %q", name)
		}
		seen[name] = true
		_, group := s.(*Group)
		_, task := s.(Task)
		batch = append(batch, &launched{
			service: s, name: name, group: group, mayBeTask: task && !group, result: make(chan outcome, 1),
		})
	}
	slices.SortStableFunc(batch, func(a, b *launched) int { return cmp.Compare(orderOf(a.service), orderOf(b.service)) })
	return batch, nil
}

// start starts members in Order, each once the one before it is ready, and reports whether they
// all started. Otherwise failure is what ended the phase: a start failure, an exit that is not a
// success of any member already running, or the start timeout; it is nil when ctx was cancelled.
// The context the members get is cancelled when start returns.
func (e *engine) start(ctx context.Context, members []Service) (complete bool, failure error) {
	batch, err := e.admit(members)
	if err != nil {
		return false, err
	}
	e.tree.join(batch)
	ctx, cancel := context.WithCancel(context.WithValue(ctx, treeKey{}, e.tree))
	defer cancel()

	for _, l := range batch {
		// An Observer may have outlasted the deadline since the last wait.
		if ctx.Err() != nil {
			return false, e.interrupted(ctx, l)
		}
		if ok, failure := e.launch(ctx, l); !ok {
			return false, failure
		}
		if failure := e.sweep(ctx); failure != nil {
			return false, failure
		}
	}
	// A last Start that ignores its context may return nil after the deadline.
	if len(batch) > 0 && ctx.Err() != nil {
		return false, e.interrupted(ctx, batch[len(batch)-1])
	}
	return true, nil
}

// launch calls l's Start and waits for it to return, handling the exits of the members already
// running meanwhile. It reports whether l started, and otherwise the failure, as start does.
func (e *engine) launch(ctx context.Context, l *launched) (ok bool, failure error) {
	e.runs = append(e.runs, l)
	l.status = e.tree.track(l.name)
	report := func(s Status) { e.tree.setStatus(context.WithoutCancel(ctx), l.status, s) }
	startCtx := context.WithValue(ctx, reportKey{}, report)
	e.tree.observe(context.WithoutCancel(ctx), Event{Kind: EventMemberStarting, Member: l.name})
	if l.mayBeTask {
		e.tree.taskStarting()
	}
	go func() { l.result <- guard(l.name, func() error { return l.service.Start(startCtx) }) }()

	for {
		select {
		case o := <-l.result:
			if o.err == nil {
				l.run()
				if l.mayBeTask {
					e.tree.taskStarted(l.task)
				}
				go e.forward(l)
				e.tree.startReturned(context.WithoutCancel(ctx), l.status)
				e.tree.observe(context.WithoutCancel(ctx), Event{Kind: EventMemberStarted, Member: l.name})
				return true, nil
			}
			if ctx.Err() != nil && o.holdsContextEnd() {
				// What else the error holds is for finish to report, as for a Start that returns later.
				l.result <- o
				return false, e.interrupted(ctx, l)
			}
			l.state = failed
			if o.isStop() {
				return false, l.wrap(o)
			}
			return false, e.failed(context.WithoutCancel(ctx), l, l.wrap(o))
		case x := <-e.exits:
			if failure := e.exit(ctx, x); failure != nil {
				return false, failure
			}
		case <-l.expiry(ctx):
			return false, e.interrupted(ctx, l)
		}
	}
}

// forward sends l to exits once it has exited.
func (e *engine) forward(l *launched) {
	select {
	case <-l.done:
	case <-e.quit:
		return
	}
	select {
	case e.exits <- l:
	case <-e.quit:
	}
}

// sweep handles the exit of every member that has exited, so that one seen before a Start keeps it
// from being called.
func (e *engine) sweep(ctx context.Context) error {
	for _, l := range e.runs {
		select {
		case <-l.done:
			if failure := e.exit(ctx, l); failure != nil {
				return failure
			}
		default:
		}
	}
	return nil
}

// interrupted returns the failure a done ctx stands for: nil when it was cancelled from outside,
// otherwise the reason the package ended it, a start timeout naming l, the member it cut short. l is
// nil when no member was starting, as when the timeout is that of a Host around this one.
func (e *engine) interrupted(ctx context.Context, l *launched) error {
	h, ok := context.Cause(ctx).(*halt)
	if !ok {
		return nil
	}
	if l == nil || !errors.Is(h.err, ErrStartTimeout) {
		return h.err
	}
	return e.failed(context.WithoutCancel(ctx), l, fmt.Errorf("host: %q: %w", l.name, ErrStartTimeout))
}

// working reports whether a member other than a companion has not exited.
func (e *engine) working() bool {
	return slices.ContainsFunc(e.runs, func(l *launched) bool { return !l.companion && !l.exited })
}

// next waits for one member to exit, or for wake, and reports whether the members should keep
// running. When not, failure is why: an exit that is not a success, or nil when ctx was cancelled.
func (e *engine) next(ctx context.Context) (up bool, failure error) {
	select {
	case <-ctx.Done():
	case <-e.wake:
		return true, nil
	case l := <-e.exits:
		if ctx.Err() == nil {
			failure = e.exit(ctx, l)
			return failure == nil, failure
		}
	}
	return false, e.interrupted(ctx, nil)
}

// exit handles the exit of l and returns the failure it is: nil for a Task that completed and for
// a panic isolated under PanicIsolate. It leaves an exit seen once ctx is done to stop, for which
// a nil exit is a clean one: a member may end because of what cancelled ctx.
func (e *engine) exit(ctx context.Context, l *launched) error {
	if l.exited || ctx.Err() != nil {
		return nil
	}
	l.exited = true
	ctx = context.WithoutCancel(ctx)
	o := guard(l.name, l.service.Err)
	switch {
	case o.isStop():
		return l.wrap(o)
	case o.isPanic() && e.tree.policy == PanicIsolate:
		l.isolated = e.failed(ctx, l, o.err)
		if l.task {
			e.tree.taskExited(true)
		}
		return nil
	case o.err != nil:
		return e.failed(ctx, l, l.wrap(o))
	case l.completes:
		e.completed(ctx, l)
		if l.task {
			e.tree.taskExited(false)
		}
		return nil
	default:
		return e.failed(ctx, l, fmt.Errorf("host: %q: %w", l.name, ErrServiceExited))
	}
}

// failed makes l failed, unless it has ended, gives the Observers an EventMemberFailed of it with err,
// and returns err.
func (e *engine) failed(ctx context.Context, l *launched, err error) error {
	e.setStatus(ctx, l, Status{State: StateFailed, Err: err})
	e.tree.observe(ctx, Event{Kind: EventMemberFailed, Member: l.name, Err: err})
	return err
}

// completed makes l completed, unless it has ended.
func (e *engine) completed(ctx context.Context, l *launched) {
	e.setStatus(ctx, l, Status{State: StateCompleted})
}

// setStatus makes s the Status of l. A member whose Start was never called has none.
func (e *engine) setStatus(ctx context.Context, l *launched, s Status) {
	if l.status != nil {
		e.tree.setStatus(ctx, l.status, s)
	}
}

// takeIsolated returns the panics isolated since it was last called, in start order.
func (e *engine) takeIsolated() []error {
	var errs []error
	for _, l := range e.runs {
		if l.isolated != nil {
			errs = append(errs, l.isolated)
			l.isolated = nil
		}
	}
	return errs
}

// stop stops every member whose Start was called, in the reverse of the start order and all under
// ctx, and returns the isolated panics not yet taken, then the stop problems in stop order. It is
// called once, and nothing else of the engine after it.
func (e *engine) stop(ctx context.Context) []error {
	close(e.quit)
	errs := e.takeIsolated()
	for _, l := range slices.Backward(e.runs) {
		errs = append(errs, e.stopMember(ctx, l)...)
	}
	return errs
}

// stopMember calls l's Stop and waits, under ctx, for it to return and then for the member to
// finish: the return of Stop alone is never taken as the member having exited. It returns at most
// one problem of the Stop, a timeout included, and one of the exit. Once ctx is done it still calls
// Stop, but for a member other than a Group waits for nothing, so such Stops may overlap those
// called after them, and their errors and panics are not reported. It reports a timeout only for a
// member that had not already finished.
func (e *engine) stopMember(ctx context.Context, l *launched) []error {
	e.tree.observe(ctx, Event{Kind: EventMemberStopping, Member: l.name})

	// With ctx done finish does not wait. It looks before Stop is called, so that a member Stop ends
	// at once does not pass for one that had finished.
	abandoned := !l.group && ctx.Err() != nil
	var finished bool
	var problem error
	if abandoned {
		finished, problem = e.finish(ctx, l)
	}

	stopped := make(chan outcome, 1)
	go func() { stopped <- guard(l.name, func() error { return l.service.Stop(ctx) }) }()

	timeout := fmt.Errorf("host: %q: %w", l.name, ErrStopTimeout)
	var problems []error
	if !abandoned {
		o, ok := receive(stopped, l.expiry(ctx))
		if !ok {
			if l.state == starting {
				// ctx is done, so this does not wait: a Start that has returned may hold a failure.
				_, problem = e.finish(ctx, l)
			}
			problems = append(problems, e.failed(ctx, l, timeout))
			if problem != nil {
				problems = append(problems, e.failed(ctx, l, problem))
			}
			return problems
		}
		switch {
		case o.err == nil || o.isStop():
		case o.panicked:
			problems = append(problems, e.failed(ctx, l, o.err))
		case !l.group && ctx.Err() != nil && o.holdsContextEnd():
			problems = append(problems, e.failed(ctx, l, fmt.Errorf("%w: %w", timeout, o.err)))
		default:
			problems = append(problems, e.failed(ctx, l, fmt.Errorf("host: stop %q: %w", l.name, o.err)))
		}
		finished, problem = e.finish(ctx, l)
	}

	switch {
	case !finished && problems == nil:
		problems = append(problems, e.failed(ctx, l, timeout))
	case problem != nil:
		problems = append(problems, e.failed(ctx, l, problem))
	case finished:
		e.completed(ctx, l)
		e.tree.observe(ctx, Event{Kind: EventMemberStopped, Member: l.name})
	}
	return problems
}

// finish waits, under ctx, for a member whose Stop has returned to finish: a pending Start to
// return and Done to close. It reports whether the member did, and the problem of a late Start or
// of the exit; the cancellation the member was asked for is none.
func (e *engine) finish(ctx context.Context, l *launched) (finished bool, problem error) {
	if l.state == starting {
		o, ok := receive(l.result, l.expiry(ctx))
		if !ok {
			return false, nil
		}
		if o.err != nil {
			l.state = failed
			if o.isStop() || o.isContextEnd() {
				return true, nil
			}
			return true, l.wrap(o)
		}
		l.run()
		e.tree.startReturned(ctx, l.status)
		e.tree.observe(ctx, Event{Kind: EventMemberStarted, Member: l.name})
	}
	if l.state == failed || l.exited {
		return true, nil
	}
	if _, ok := receive(l.done, l.expiry(ctx)); !ok {
		return false, nil
	}
	o := guard(l.name, l.service.Err)
	if o.err == nil || o.isStop() || o.isCancellation() {
		return true, nil
	}
	return true, l.wrap(o)
}

// withDeadline returns a context that carries the values and the cancellation of parent and ends
// with context.DeadlineExceeded, and with cause as its cause, once d has elapsed on clk.
func withDeadline(clk clock.Clock, parent context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	if clock.IsSystem(clk) {
		return context.WithTimeoutCause(parent, d, cause)
	}

	ctx, cancel := context.WithCancelCause(parent)
	c := &clockContext{Context: ctx, deadline: clk.Now().Add(d), cause: cause}
	stop := clk.AfterFunc(d, func() { cancel(cause) })
	return c, func() {
		stop()
		cancel(nil)
	}
}

// clockContext is the context withDeadline returns for a clock other than the system clock. A
// context derived from it with a cancellation of its own ends with context.Canceled and the same
// cause.
type clockContext struct {
	context.Context
	deadline time.Time
	cause    error
}

// Deadline returns the clock's deadline, or the parent's when that is earlier.
func (c *clockContext) Deadline() (time.Time, bool) {
	if d, ok := c.Context.Deadline(); ok && d.Before(c.deadline) {
		return d, true
	}
	return c.deadline, true
}

// Err returns context.DeadlineExceeded when the clock ended the context, and otherwise why it
// ended, or nil while it has not.
func (c *clockContext) Err() error {
	err := c.Context.Err()
	if err != nil && context.Cause(c.Context) == c.cause {
		return context.DeadlineExceeded
	}
	return err
}
