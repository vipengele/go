package daemon

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/host"
)

// UseReload adds to h two Companions. "reload" reloads the configuration when the process
// receives SIGHUP, and "reload-halt" stops h after a Reload that panicked, which under
// host.PanicIsolate the exit of "reload" alone does not. It is called once for a Host, before Run or
// in a Configure step.
//
// Each round calls load once and offers the result to every running member of h, those of Groups
// included, that implements Reloader[T], in start order and one at a time. The load and every Reload
// of a round share one deadline, the start timeout on the clock of h, and one Correlation ID.
//
// A load that fails, panics or overruns the deadline rejects the configuration: a Warn is logged,
// no member is called and h keeps running. The error may quote a configuration value, so the Warn
// classifies the failure without its text, as "Logging" in the package documentation lists, and the
// error itself is the Err of the host.EventReloadRejected an Observer gets. A Reload that returns
// an error, panics or overruns the deadline is fatal, a panic under host.PanicIsolate too: the
// "reload" Companion exits with the failure, which stops h and names the member, as a
// *host.PanicError or with ErrReloadTimeout. The stop of h interrupts a round, which is no failure, and no Reload begins
// after it; one still running is abandoned, and may run alongside its member's Stop.
//
// The Observers get the reload events with a context that is never cancelled, in the stop phase too,
// where that of the Host's own events is the grace period's.
//
// The Companion takes SIGHUP from its Start, once the instance lock is held and before the Boot of
// the update guard, until its Stop, after that of every member started later. Before then a SIGHUP
// has its default action, which ends the process. One received before host.EventReady is logged at
// Warn, and any number of those begin one round after it. Any number during a round begin one more,
// and one received while h stops is dropped. A Host that dropped a batch of members never comes to
// host.EventReady, and so never reloads. On Windows, where there is no SIGHUP, a reload never fires.
// A nil load is a start failure.
func UseReload[T any](h *host.Host, load func(context.Context) (T, error)) {
	hook, err := newReloadHook(load)
	r := newReloadCompanion(h, hook, err)
	h.Add(r, newReloadHalt(r))
}

// reloadCompanion is the Companion UseReload adds. The embedded Service runs watch.
type reloadCompanion struct {
	host.Service
	h *host.Host

	// hook is the load, nil when err, which Start returns, says why there is none.
	hook *reloadHook
	err  error

	// notify and unnotify subscribe a channel to signals and cancel the subscription.
	notify   func(c chan<- os.Signal, sig ...os.Signal)
	unnotify func(c chan<- os.Signal)

	// hangup receives the SIGHUPs. Its capacity of one coalesces those that arrive while a round runs
	// into one more. ready closes at host.EventReady.
	hangup chan os.Signal
	ready  chan struct{}

	// mu guards the fields below. subscribed and stopped record that Start subscribed and that Stop
	// was called.
	mu         sync.Mutex
	subscribed bool
	stopped    bool

	// order is the position of each member, by name, among those that have started. Members of
	// different Groups that share a name share the first position.
	order map[string]int

	// stopping is set at host.EventStopping, which calls cancel, the end of the round in progress.
	stopping bool
	cancel   context.CancelFunc
}

func newReloadCompanion(h *host.Host, hook *reloadHook, err error) *reloadCompanion {
	r := &reloadCompanion{
		h:        h,
		hook:     hook,
		err:      err,
		notify:   signal.Notify,
		unnotify: signal.Stop,
		hangup:   make(chan os.Signal, 1),
		ready:    make(chan struct{}),
		order:    make(map[string]int),
	}
	r.Service = host.NewService("reload", r.watch)
	return r
}

// Companion returns true.
func (*reloadCompanion) Companion() bool { return true }

// Order returns orderReload.
func (*reloadCompanion) Order() int { return orderReload }

// Start subscribes to SIGHUP.
func (r *reloadCompanion) Start(ctx context.Context) error {
	if r.err != nil {
		return r.err
	}
	r.subscribe()
	return r.Service.Start(ctx)
}

// subscribe subscribes to SIGHUP, unless Stop was called, which may overtake Start.
func (r *reloadCompanion) subscribe() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.stopped {
		r.notify(r.hangup, syscall.SIGHUP)
		r.subscribed = true
	}
}

// Stop cancels the subscription, so not before the other members have stopped: a SIGHUP while they
// do must not end the process.
func (r *reloadCompanion) Stop(ctx context.Context) error {
	r.mu.Lock()
	r.stopped = true
	if r.subscribed {
		r.unnotify(r.hangup)
	}
	r.mu.Unlock()
	return r.Service.Stop(ctx)
}

// Observe records the start order, and lets the rounds begin at host.EventReady and none after
// host.EventStopping. That one ends a round too, since Stop comes only after the other members'.
func (r *reloadCompanion) Observe(_ context.Context, e host.Event) {
	switch e.Kind {
	case host.EventMemberStarted:
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.order[e.Member]; !ok {
			r.order[e.Member] = len(r.order)
		}
	case host.EventReady:
		close(r.ready)
	case host.EventStopping:
		r.mu.Lock()
		defer r.mu.Unlock()
		r.stopping = true
		if r.cancel != nil {
			r.cancel()
		}
	}
}

// watch is the run of the Companion: a round for each SIGHUP, until one fails.
func (r *reloadCompanion) watch(ctx context.Context, report func(host.Status)) error {
	report(host.Running())
	r.awaitReady(ctx)
	for {
		select {
		case <-r.hangup:
			if err := r.round(ctx); err != nil {
				return err
			}
		case <-ctx.Done():
			return nil
		}
	}
}

// awaitReady returns at host.EventReady or once ctx is done. It logs each SIGHUP received meanwhile,
// unless the Host stops, and leaves one in hangup for them all.
func (r *reloadCompanion) awaitReady(ctx context.Context) {
	pending := false
	for {
		select {
		case <-r.hangup:
			pending = true
			if !r.isStopping() {
				r.h.Logger().LogAttrs(ctx, slog.LevelWarn, msgReloadWaiting)
			}
		case <-r.ready:
			if pending {
				select {
				case r.hangup <- syscall.SIGHUP:
				default: // one received since stands for them all
				}
			}
			return
		case <-ctx.Done():
			return
		}
	}
}

// isStopping reports whether host.EventStopping has come.
func (r *reloadCompanion) isStopping() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopping
}

// round runs one round, and none once the Host stops. The round is an operation of its own.
func (r *reloadCompanion) round(ctx context.Context) error {
	ctx, done := execctx.NewUnitOfWork(ctx)
	defer done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !r.begin(cancel) {
		return nil
	}
	return reloadRound{
		hook: r.hook,
		log:  r.h.Logger(),
		newContext: func(parent context.Context) (context.Context, context.CancelFunc) {
			return withDeadline(r.h.Clock(), parent, r.h.StartTimeout())
		},
		observe: hostObserver(r.h),
	}.run(ctx, r.targets(ctx))
}

// begin has host.EventStopping call cancel, and reports false when it has already come.
func (r *reloadCompanion) begin(cancel context.CancelFunc) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancel = cancel
	return !r.stopping
}

// targets returns the members to offer the configuration to in the round of ctx, in start order.
// They have all started: from host.EventReady on, the Host takes no more members.
func (r *reloadCompanion) targets(ctx context.Context) []reloadTarget {
	var targets []reloadTarget
	for _, m := range r.h.Members() {
		if r.hook.accepts(m) {
			targets = append(targets, r.target(ctx, m))
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	slices.SortStableFunc(targets, func(a, b reloadTarget) int { return cmp.Compare(r.order[a.name], r.order[b.name]) })
	return targets
}

// target returns the reloadTarget of m. ctx is that of the round without its deadline, which
// host.EventStopping has cancelled by the time its Observe returns.
func (r *reloadCompanion) target(ctx context.Context, m host.Service) reloadTarget {
	name := m.Name()
	return reloadTarget{
		name:    name,
		running: func() bool { return !closed(m.Done()) },
		reload: func(round context.Context, offer offerFunc) outcome {
			// Looked at here, in the goroutine that calls Reload, which may first run after the stop began.
			if err := ctx.Err(); err != nil {
				return outcome{err: err}
			}
			o := guard(name, func() error {
				_, err := offer(round, m)
				return err
			})
			if o.err != nil && !o.isPanic() && ctx.Err() != nil {
				return outcome{err: ctx.Err()}
			}
			return outcome{err: memberPanic(name, o.err)}
		},
	}
}

// memberPanic returns err, or, when it holds a *host.PanicError, the innermost of those as one of
// the member called name, so the failure names the member whose Reload it is.
func memberPanic(name string, err error) error {
	var p *host.PanicError
	for cause := err; errors.As(cause, &p); {
		cause, _ = p.Value.(error)
	}
	if p == nil {
		return err
	}
	return &host.PanicError{Member: name, Value: p.Value, Stack: p.Stack}
}

// reloadHalt is the second Companion of UseReload. host.PanicIsolate keeps a member that exits with
// a *host.PanicError from stopping anything, and a Reload panic is fatal under either policy, so
// this one asks the Host to stop once the "reload" Companion has exited with one.
type reloadHalt struct{ host.Service }

func newReloadHalt(reload host.Service) reloadHalt {
	return reloadHalt{host.NewService("reload-halt", func(ctx context.Context, report func(host.Status)) error {
		report(host.Running())
		select {
		case <-reload.Done():
			if errors.As(reload.Err(), new(*host.PanicError)) {
				return host.ErrStop
			}
			<-ctx.Done()
		case <-ctx.Done():
		}
		return nil
	})}
}

// Companion returns true.
func (reloadHalt) Companion() bool { return true }

// Order returns orderReload.
func (reloadHalt) Order() int { return orderReload }

// hostObserver returns a function that gives an Event to the Observers of h. Outside the stop phase
// they are promised a context that is never cancelled, which those of a start phase, a reload round
// and a Confirm are not. In the stop phase they get one too, not the grace period's.
func hostObserver(h *host.Host) func(context.Context, host.Event) {
	return func(ctx context.Context, e host.Event) { h.Observe(context.WithoutCancel(ctx), e) }
}
