package telemetry

import (
	"context"
	"math"
	"sync"
	"time"

	telemetry "go.vipengele.org/telemetry/core"
)

// runnerName is the name of the Runner Setup returns.
const runnerName = "telemetry"

// shutdownMarginMax is the most time Stop keeps back from its context's deadline for the
// Supervisor to see it return.
const shutdownMarginMax = 250 * time.Millisecond

// runner keeps a Telemetry for the daemon's lifetime. Its Order is the lowest there is, so the
// Supervisor, which stops Runners in reverse start order, stops it after every other Runner and its
// Stop flushes the spans, metrics and log records of their shutdown, provided it is listed ahead of
// every other Runner with that Order: a Runner with Order math.MinInt listed before it starts before
// it and stops after it, and its shutdown records are lost.
//
// Its Stop runs within what remains of the Supervisor's grace period once the other Runners have
// stopped: a tool sizes daemon.WithGrace to cover their stop and the final export. A flush cut short
// by the grace loses the records not yet exported. When another Runner has spent the grace period,
// Stop still starts the shutdown with the expired context, and the core then gives each signal only
// its floor; a later Shutdown, the tool's deferred one included, waits for that shutdown and cannot
// extend it, so its timeout bounds only how long the process waits. A tool whose final flush needs
// more time sizes the grace period so it does not run out. The span of the runner's own stop ends after the
// shutdown and is never exported.
//
// Stop bounds the shutdown by a deadline earlier than the one of its context by a margin, a tenth
// of the time remaining and at most shutdownMarginMax. The Supervisor reports a Runner still
// stopping when its context ends as ErrStopTimeout, so a shutdown that ran up to that deadline, an
// export blocked on a collector that is down, would fail the daemon's stop. The margin is read on the wall clock: under daemon.WithClock with
// a clock other than the system one, whose grace deadline is not a wall-clock time, Stop may keep no
// margin and a blocked export can still end in ErrStopTimeout.
type runner struct {
	t            *telemetry.Telemetry
	errorHandler func(error)

	done     chan struct{}
	stopOnce sync.Once
}

func newRunner(t *telemetry.Telemetry, errorHandler func(error)) *runner {
	return &runner{t: t, errorHandler: errorHandler, done: make(chan struct{})}
}

// Name returns "telemetry".
func (r *runner) Name() string { return runnerName }

// Order returns math.MinInt, which places the runner before every other Runner.
func (r *runner) Order() int { return math.MinInt }

// Start starts the process metrics and returns nil. A metric that fails to register goes to the
// error handler, and a collector that is down shows only as export errors there, so neither fails
// the daemon.
func (r *runner) Start(context.Context) error {
	if err := startProcessMetrics(r.t.MeterProvider()); err != nil {
		r.report(err)
	}
	return nil
}

// Done is closed once Stop has shut the Telemetry down.
func (r *runner) Done() <-chan struct{} { return r.done }

// Err returns nil: the runner exits only when stopped.
func (r *runner) Err() error { return nil }

// Stop flushes and shuts the Telemetry down within ctx, as telemetry.Telemetry.Shutdown does, ending
// the shutdown a margin before ctx's deadline, and returns nil: the error of the shutdown, an export that failed or a flush the deadline cut short,
// goes to the error handler, since a collector that is down must not fail the daemon's stop. The
// error handler runs before Stop returns.
func (r *runner) Stop(ctx context.Context) error {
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
func (r *runner) report(err error) {
	if r.errorHandler != nil {
		r.errorHandler(err)
	}
}
