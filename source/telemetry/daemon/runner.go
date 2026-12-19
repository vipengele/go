package daemon

import (
	"context"
	"math"
	"sync"

	telemetry "go.vipengele.org/telemetry/core"
)

// runnerName is the name of the Runner Setup returns.
const runnerName = "telemetry"

// runner keeps a Telemetry for the daemon's lifetime. Its Order is the lowest there is, so the
// Supervisor, which stops Runners in reverse start order, stops it after every other Runner and its
// Stop flushes the spans, metrics and log records of their shutdown.
//
// Its Stop runs within what remains of the Supervisor's grace period once the other Runners have
// stopped: a tool sizes daemon.WithGrace to cover their stop and the final export. A flush cut short
// by the grace loses the records not yet exported. The span of the runner's own stop ends after the
// shutdown and is never exported.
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

// Stop flushes and shuts the Telemetry down within ctx, as telemetry.Telemetry.Shutdown does, and
// returns nil: the error of the shutdown, an export that failed or a flush the deadline cut short,
// goes to the error handler, since a collector that is down must not fail the daemon's stop.
func (r *runner) Stop(ctx context.Context) error {
	r.stopOnce.Do(func() {
		defer close(r.done)
		if err := r.t.Shutdown(ctx); err != nil {
			r.report(err)
		}
	})
	return nil
}

// report hands err to the error handler, or discards it without one.
func (r *runner) report(err error) {
	if r.errorHandler != nil {
		r.errorHandler(err)
	}
}
