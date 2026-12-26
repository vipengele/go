package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/host"
)

// UseWindowsService adds to h a Companion, called "windows-service", that reports to the Windows
// service control manager (SCM) when it started the process, and otherwise does nothing. It is
// called once for a Host, and before UseInstanceLock and any other member with host.OrderFirst is
// added: those start in the order added, so the SCM then hears of the stop only once the lock is
// released.
//
// The service is start-pending, with a wait hint of the start timeout, until host.EventReady or until
// the start timeout has passed since the Companion started, whichever comes first. It is then running,
// accepting Stop and Shutdown. The SCM takes a service that is start-pending past its wait hint for
// hung and sends it no Stop, so a Host that a long Task keeps from host.EventReady, or that dropped a
// batch of members and never comes to it, is reported running all the same.
//
// The service is stop-pending, with a wait hint of the grace period plus a margin, once the Host stops
// or the SCM sends either control, which stops the Host without a failure. Interrogate is answered
// with the current status.
//
// The service has stopped once the Companion's turn to stop comes, with an exit code (ADR-0034): 0
// when the SCM asked for the stop, whatever failed; WindowsRestartExitCode when every failure of a
// member is a requested restart, as after a rollback of UseUpdateGuard; and WindowsFailureExitCode
// otherwise, a stop with no failure included. The Host then waits for the SCM to be told, at most
// for what is left of the grace period or a few seconds, whichever is longer.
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
	dispatches bool   // the dispatcher was launched
	stopped    bool   // the service is ending: the Companion's turn to stop has come
	hostNode   string // the ID of the Host's execution context, set at host.EventStopping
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

// watch is the run of the Companion. It has the service reported running once the start timeout has
// passed, the wait hint of start-pending, when host.EventReady has not come by then. It exits with
// host.ErrStop once the SCM asked for the stop, and with the dispatcher's error when that returns by
// itself. A dispatcher that returns because the service is ending leaves it running until Stop, which
// reports the error.
func (w *windowsCompanion) watch(ctx context.Context, report func(host.Status)) error {
	report(host.Running())
	pending, cancel := withDeadline(w.h.Clock(), context.WithoutCancel(ctx), w.h.StartTimeout())
	defer cancel()
	expired := pending.Done()
	for {
		select {
		case <-expired:
			w.tell(scmReady)
			expired = nil
		case <-w.stopRequested:
			return host.ErrStop
		case <-w.dispatched:
			w.mu.Lock()
			stopped := w.stopped
			w.mu.Unlock()
			if !stopped {
				return w.dispatchErr
			}
			<-ctx.Done()
			return nil
		case <-ctx.Done():
			return nil
		}
	}
}

// Observe passes the progress of the Host on to the handler and keeps the failures that decide the
// exit code. At the Companion's own turn to stop it also ends the service and waits for the SCM to be
// told, windowsStopMargin at most: a process that ends before that is relaunched as crashed, even when
// an administrator stopped it. The Host waits for Observe whatever is left of the grace period, but
// for the Stop that follows only within it. The lock is not held during the wait, since the handler
// takes it for the exit code.
func (w *windowsCompanion) Observe(ctx context.Context, e host.Event) {
	switch e.Kind {
	case host.EventReady:
		w.tell(scmReady)
	case host.EventStopping:
		w.mu.Lock()
		w.hostNode = execctx.ID(ctx)
		w.mu.Unlock()
		w.tell(scmStopping)
	case host.EventMemberFailed:
		w.mu.Lock()
		w.failures = append(w.failures, e.Err)
		w.mu.Unlock()
	case host.EventMemberStopping:
		if e.Member == w.Name() && w.takeTurn(ctx) {
			ctx, cancel := withDeadline(w.h.Clock(), context.WithoutCancel(ctx), windowsStopMargin)
			defer cancel()
			_ = w.end(ctx) // a stop problem is for Stop to report
		}
	}
}

// takeTurn reports whether ctx, of a host.EventMemberStopping with the Companion's name, is of the
// Companion's own, and if so marks the service as ending. A member of a Group may have the name too,
// but its events carry the Group's execution context, and the Companion's that of the Host.
func (w *windowsCompanion) takeTurn(ctx context.Context) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if execctx.ID(ctx) != w.hostNode {
		return false
	}
	w.stopped = true
	return true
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
