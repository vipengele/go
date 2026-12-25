package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"go.vipengele.org/host"
)

// UseWindowsService adds to h a Companion, called "windows-service", that reports to the Windows
// service control manager (SCM) when it started the process, and otherwise does nothing. It is
// called once for a Host, and before UseInstanceLock and any other member with host.OrderFirst is
// added: those start in the order added, so the SCM then hears of the stop only once the lock is
// released.
//
// The service is start-pending, with a wait hint of the start timeout, until host.EventReady, then
// running, accepting Stop and Shutdown. It is stop-pending, with a wait hint of the grace period plus
// a margin, once the Host stops or the SCM sends either control, which stops the Host without a
// failure. Interrogate is answered with the current status.
//
// The service has stopped once the Companion's Stop is called, with an exit code (ADR-0034): 0 when
// the SCM asked for the stop, whatever failed; WindowsRestartExitCode when every failure of a
// member is a requested restart, as after a rollback of UseUpdateGuard; and WindowsFailureExitCode
// otherwise, a stop with no failure included. A Host whose grace period is spent waits a few
// seconds more for the SCM to be told.
//
// An error finding out whether the SCM started the process, or connecting to it, is a start failure.
// Losing it later is a failure of the member, which stops the Host. The SCM gives up on a process that
// does not connect within about 30 seconds, and the steps of the Host that run before any member
// starts count against that; when one of them fails, the SCM is told nothing.
func UseWindowsService(h *host.Host) { h.Add(newWindowsCompanion(h)) }

// windowsCompanion is the Companion UseWindowsService adds. The embedded Service runs watch.
type windowsCompanion struct {
	host.Service
	h                 *host.Host
	isWindowsService  func() (bool, error)
	runWindowsService func(execute scmExecute) error

	// events is what the handler reports to the SCM next. It has room for each event once, which is
	// how often tell sends one, so a send never blocks.
	events chan scmEvent

	// handling closes once the handler runs, and stopRequested once the SCM asked for the stop.
	handling      chan struct{}
	stopRequested chan struct{}

	// dispatched closes once the dispatcher has returned; dispatchErr is written before that and
	// read only after.
	dispatched  chan struct{}
	dispatchErr error

	// mu guards the fields below.
	mu         sync.Mutex
	dispatches bool // the dispatcher was launched
	stopped    bool
	outlasted  bool // the wait past the grace period was taken
	told       [scmEvents]bool
	failures   []error
}

func newWindowsCompanion(h *host.Host) *windowsCompanion {
	w := &windowsCompanion{
		h:                 h,
		isWindowsService:  hostIsWindowsService,
		runWindowsService: hostRunWindowsService,
		events:            make(chan scmEvent, scmEvents),
		handling:          make(chan struct{}),
		stopRequested:     make(chan struct{}),
		dispatched:        make(chan struct{}),
	}
	w.Service = host.NewService("windows-service", w.watch)
	return w
}

// Companion returns true.
func (*windowsCompanion) Companion() bool { return true }

// Order returns orderWindowsService.
func (*windowsCompanion) Order() int { return orderWindowsService }

// Start launches the SCM's dispatcher when the process runs as a service, and returns once the SCM
// has called the handler.
func (w *windowsCompanion) Start(ctx context.Context) error {
	service, err := w.isWindowsService()
	if err != nil {
		return fmt.Errorf("daemon: windows service: %w", err)
	}
	if service && w.dispatch() {
		select {
		case <-w.handling:
		case <-w.dispatched:
			// A handler that a Stop has already ended is no failure to start.
			if !closed(w.handling) {
				if w.dispatchErr != nil {
					return w.dispatchErr
				}
				return errors.New("daemon: windows service: the service control manager never started the service")
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return w.Service.Start(ctx)
}

// dispatch launches the dispatcher, unless Stop was called, and reports whether it did.
func (w *windowsCompanion) dispatch() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.dispatches {
		return false
	}
	w.dispatches = true
	go func() {
		if err := w.runWindowsService(w.handle); err != nil {
			w.dispatchErr = fmt.Errorf("daemon: windows service: %w", err)
		}
		close(w.dispatched)
	}()
	return true
}

// handle is the service handler. It serves the SCM until scmEnded and returns the exit code.
func (w *windowsCompanion) handle(requests <-chan scmRequest, report func(scmStatus)) uint32 {
	session := newSCMSession(w.h.StartTimeout(), w.h.Grace(), report)
	close(w.handling)
	stopRequested := session.serve(requests, w.events, func() { close(w.stopRequested) })

	w.mu.Lock()
	defer w.mu.Unlock()
	return windowsExitCode(stopRequested, errors.Join(w.failures...))
}

// watch is the run of the Companion: it exits with host.ErrStop once the SCM asked for the stop, and
// with the dispatcher's error when that returns by itself.
func (w *windowsCompanion) watch(ctx context.Context) error {
	select {
	case <-w.stopRequested:
		return host.ErrStop
	case <-w.dispatched:
		return w.dispatchErr
	case <-ctx.Done():
		return nil
	}
}

// Observe passes the progress of the Host on to the handler and keeps the failures that decide the
// exit code. A process that ends before the SCM hears of the stop is relaunched as crashed, even when
// an administrator stopped it, and the Host does not wait for Stop past the grace period. So Observe,
// which the Host does wait for, then ends the service itself: just before that Stop when the grace
// period is already spent, and when the Host reports the Stop timed out when it ends during it.
func (w *windowsCompanion) Observe(ctx context.Context, e host.Event) {
	switch e.Kind {
	case host.EventReady:
		w.tell(scmReady)
	case host.EventStopping:
		w.tell(scmStopping)
	case host.EventMemberFailed:
		w.mu.Lock()
		w.failures = append(w.failures, e.Err)
		stopped := w.stopped
		w.mu.Unlock()
		// A member of a Group may share the name, and before Stop the SCM would be told too early.
		if stopped && e.Member == w.Name() && errors.Is(e.Err, host.ErrStopTimeout) {
			w.endPastGrace(ctx)
		}
	case host.EventMemberStopping:
		if e.Member == w.Name() && ctx.Err() != nil {
			w.endPastGrace(ctx)
		}
	}
}

// endPastGrace ends the service and waits windowsStopMargin for the SCM to be told, whatever became
// of ctx. Only its first call does, so a Host waits no longer than one margin.
func (w *windowsCompanion) endPastGrace(ctx context.Context) {
	w.mu.Lock()
	outlasted := w.outlasted
	w.outlasted = true
	w.mu.Unlock()
	if outlasted {
		return
	}
	ctx, cancel := withDeadline(w.h.Clock(), context.WithoutCancel(ctx), windowsStopMargin)
	defer cancel()
	_ = w.end(ctx) // a stop problem of a Stop not waited for is not reported either
}

// tell has the handler report e, the first time it is told.
func (w *windowsCompanion) tell(e scmEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.told[e] {
		w.told[e] = true
		w.events <- e
	}
}

// end ends the handler and waits, under ctx, for the dispatcher to have told the SCM. It does nothing
// when no dispatcher was launched.
func (w *windowsCompanion) end(ctx context.Context) error {
	w.mu.Lock()
	dispatches := w.dispatches
	w.mu.Unlock()
	if !dispatches {
		return nil
	}
	w.tell(scmEnded)
	select {
	case <-w.dispatched:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop ends the service and returns once the SCM has been told. It returns the dispatcher's error,
// unless Start or Err has already reported it.
func (w *windowsCompanion) Stop(ctx context.Context) error {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()

	// Before the handler ends, so that watch does not take that for the dispatcher failing.
	err := w.Service.Stop(ctx)
	if endErr := w.end(ctx); endErr != nil {
		return endErr
	}
	exit := w.Err()
	if !closed(w.handling) || exit != nil && !errors.Is(exit, host.ErrStop) {
		return err
	}
	return errors.Join(err, w.dispatchErr)
}
