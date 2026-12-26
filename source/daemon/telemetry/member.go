package telemetry

import (
	"context"
	"sync"
	"time"

	"go.vipengele.org/host"
	telemetry "go.vipengele.org/telemetry/core"
)

// memberName is the name of the member Result.Use adds.
const memberName = "telemetry"

// shutdownMarginMax is the most time Stop keeps back from its context's deadline for the
// Host to see it return.
const shutdownMarginMax = 250 * time.Millisecond

// member is the Companion that keeps a Telemetry for the Host's lifetime, and the Observer that
// turns the Host's events into spans. As a member it receives every event from before the first
// member of its batch starts. Its Order is host.OrderFirst, so the Host, which stops members in
// reverse start order, stops it after every member of another Order and its Stop flushes the spans,
// metrics and log records of their shutdown. Members with host.OrderFirst start in the order added:
// one added before it starts before it and stops after it, and the records of its shutdown are lost.
//
// Its Stop runs within what remains of the Host's grace period once the members started after it
// have stopped: a tool sizes host.WithGrace to cover their stop and the final export. A flush cut short
// by the grace loses the records not yet exported. When another member has spent the grace period,
// Stop still starts the shutdown with the expired context, and the core then gives each signal only
// its floor; the Host does not wait for that Stop, and a later Shutdown, the tool's deferred one
// included, waits for that shutdown and cannot extend it, so its timeout bounds only how long the
// process waits. A tool whose final flush needs more time sizes the grace period so it does not run
// out. The span of the member's own stop ends after the shutdown and is never exported.
//
// Stop bounds the shutdown by a deadline earlier than the one of its context by a margin, a tenth
// of the time remaining and at most shutdownMarginMax. The Host reports a member still
// stopping when its context ends as host.ErrStopTimeout, so a shutdown that ran up to that deadline,
// an export blocked on a collector that is down, would fail the Host's stop. The margin is read on the
// wall clock: under host.WithClock with a clock other than the system one, whose grace deadline is not
// a wall-clock time, Stop may keep no margin and a blocked export can still end in host.ErrStopTimeout.
type member struct {
	t            *telemetry.Telemetry
	spans        *observer
	errorHandler func(error)

	done     chan struct{}
	stopOnce sync.Once
}

func newMember(t *telemetry.Telemetry, spans *observer, errorHandler func(error)) *member {
	return &member{t: t, spans: spans, errorHandler: errorHandler, done: make(chan struct{})}
}

// Name returns "telemetry".
func (r *member) Name() string { return memberName }

// Order returns host.OrderFirst.
func (r *member) Order() int { return host.OrderFirst }

// Companion returns true: telemetry never keeps the Host running.
func (r *member) Companion() bool { return true }

// Observe starts or ends the span of e.
func (r *member) Observe(ctx context.Context, e host.Event) { r.spans.Observe(ctx, e) }

// Start starts the process metrics and returns nil. A metric that fails to register goes to the
// error handler, and a collector that is down shows only as export errors there, so neither fails
// the Host.
func (r *member) Start(context.Context) error {
	if err := startProcessMetrics(r.t.MeterProvider()); err != nil {
		r.report(err)
	}
	return nil
}

// Done is closed once Stop has shut the Telemetry down.
func (r *member) Done() <-chan struct{} { return r.done }

// Err returns nil: the member exits only when stopped.
func (r *member) Err() error { return nil }

// Stop flushes and shuts the Telemetry down within ctx, as telemetry.Telemetry.Shutdown does, ending
// the shutdown a margin before ctx's deadline, and returns nil: the error of the shutdown, an export that failed or a flush the deadline cut short,
// goes to the error handler, since a collector that is down must not fail the Host's stop. The
// error handler runs before Stop returns.
func (r *member) Stop(ctx context.Context) error {
	r.stopOnce.Do(func() {
		defer close(r.done)
		shutdownCtx, cancel := withShutdownMargin(ctx)
		defer cancel()
		if err := r.t.Shutdown(shutdownCtx); err != nil {
			r.report(err)
		}
	})
	return nil
}

// withShutdownMargin returns ctx with a deadline earlier than its own by a tenth of the time
// remaining, at most shutdownMarginMax, read on the wall clock. A ctx with no deadline, or one already passed, is returned
// as it is.
func withShutdownMargin(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return ctx, func() {}
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, deadline.Add(-min(remaining/10, shutdownMarginMax)))
}

// report hands err to the error handler, or discards it without one.
func (r *member) report(err error) {
	if r.errorHandler != nil {
		r.errorHandler(err)
	}
}
