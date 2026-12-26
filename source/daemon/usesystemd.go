package daemon

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon/systemd"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver/health"
)

// The messages of the records about the systemd notification protocol of UseSystemd, both at Warn with no
// "member" and the error under "err": msgNotifyFailed, with the
// state that was not sent under "state", for a notification that failed, and msgWatchdogDisabled for
// a watchdog setting that cannot be parsed. Nothing is logged when the process runs outside systemd.
const (
	msgNotifyFailed     = "systemd notify failed"
	msgWatchdogDisabled = "systemd watchdog disabled"
)

// UseSystemd adds to h a Companion, called "systemd", that speaks the systemd notification protocol,
// with the environment of h.LookupEnv. It is called once for a Host.
//
// It sends READY=1 on host.EventReady, so once every member has started and no Task is left that
// could add another, a member that is waiting (host.Waiting) included, and STOPPING=1 as the stop phase begins, before any member's Stop. It starts
// after the companions of UseInstanceLock, UseReload, UseUpdateGuard and UseHealth: a process in
// which one of those fails to start, for a held lock or an update rolled back, sends neither, while
// one whose later member fails to start sends STOPPING=1 alone.
//
// Under a Type=notify unit, systemd ends a service that has not sent READY=1 within TimeoutStartSec,
// so the unit needs one longer than the Tasks of h take. A Host that dropped a batch of members
// never becomes ready, so systemd ends it at that limit, and Restart= says whether it starts again.
// daemon/service writes no TimeoutStartSec=: its units have systemd's default unless a drop-in sets
// one.
//
// When systemd expects watchdog pings, WATCHDOG=1 is sent right after READY=1 and then every half
// of WATCHDOG_USEC, on the clock of h, until just before STOPPING=1. With UseHealth each ping is
// sent only when every Liveness check of its Health passes, so systemd restarts a process that is
// not live. A WATCHDOG_USEC or WATCHDOG_PID that cannot be parsed is logged as a warning and leaves
// the watchdog off.
//
// A notification that cannot be sent is logged as a warning through h.Logger and fails nothing.
// Outside systemd, and on any operating system but Linux, nothing is sent and nothing is logged.
func UseSystemd(h *host.Host) {
	h.Add(&systemdCompanion{Service: idle("systemd"), h: h})
}

// systemdCompanion is the Companion UseSystemd adds.
type systemdCompanion struct {
	host.Service
	h        *host.Host
	watchdog watchdog

	// started is set once Start was called. A member observes the start phase from its beginning, so
	// without this a Host that stops before then, as for a held instance lock, sends STOPPING=1.
	started atomic.Bool
}

// Companion returns true.
func (*systemdCompanion) Companion() bool { return true }

// Order returns orderSystemd.
func (*systemdCompanion) Order() int { return orderSystemd }

// Start has the events that follow notify systemd.
func (c *systemdCompanion) Start(ctx context.Context) error {
	c.started.Store(true)
	return c.Service.Start(ctx)
}

// Observe notifies systemd of host.EventReady and host.EventStopping.
func (c *systemdCompanion) Observe(ctx context.Context, e host.Event) {
	if !c.started.Load() {
		return
	}
	switch e.Kind {
	case host.EventReady:
		notifySystemd(ctx, c.h.LookupEnv, c.h.Logger(), systemd.Ready)
		c.watchdog.armSystemd(ctx, c.h.LookupEnv, c.h.Logger(), c.h.Clock(), c.live)
	case host.EventStopping:
		c.watchdog.disarm()
		notifySystemd(ctx, c.h.LookupEnv, c.h.Logger(), systemd.Stopping)
	}
}

// live reports whether the watchdog may ping: always without UseHealth, and with it only while every
// Liveness check of its Health passes.
func (c *systemdCompanion) live(ctx context.Context) bool {
	for _, m := range c.h.Members() {
		if hc, ok := m.(*healthCompanion); ok {
			return live(ctx, hc.health)
		}
	}
	return true
}

// notifySystemd sends state to systemd, found through lookup, and logs a failure to send it.
func notifySystemd(ctx context.Context, lookup func(string) (string, bool), log *logging.Logger, state string) {
	if _, err := systemd.Notify(lookup, state); err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, msgNotifyFailed, slog.String("state", state), slog.Any("err", err))
	}
}

// armSystemd arms w when systemd, found through lookup, expects pings: a tick at once and then
// every half of the interval it reports, on clk, each pinging only when live reports true. Half the
// interval is the target the ticks are scheduled for, not a deadline: a tick, the liveness
// snapshot plus the WATCHDOG=1 write, that runs past it starts the next tick as soon as it
// finishes, so its ping is late against that schedule by the overrun. The write alone is bounded
// at the one second systemd.Notify puts on it (notifyTimeout). systemd restarts the process only
// when the time since the preceding accepted ping exceeds the whole interval. A watchdog setting
// that cannot be parsed is logged and arms nothing.
func (w *watchdog) armSystemd(ctx context.Context, lookup func(string) (string, bool), log *logging.Logger,
	clk clock.Clock, live func(context.Context) bool,
) {
	interval, enabled, err := systemd.WatchdogInterval(lookup)
	if err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, msgWatchdogDisabled, slog.Any("err", err))
		return
	}
	if !enabled {
		return
	}
	// The watchdog outlives the run's cancellation, which only disarms it at the stop phase, but
	// keeps the execution node so what a check or a failed ping logs belongs to the run.
	wctx := context.WithoutCancel(ctx)
	w.arm(clk, interval/2, func() bool { return live(wctx) }, func() {
		notifySystemd(wctx, lookup, log, systemd.Watchdog)
	})
}

// live reports whether every Liveness check of h passes, each under the check timeout of h.
func live(ctx context.Context, h *health.Health) bool { return h.SnapshotOf(ctx, health.Liveness).Live }

// watchdog is the systemd watchdog timer. stop cancels the armed tick, and stopped, once set by
// disarm, keeps every tick from pinging or arming the next, including a tick whose live was
// already running when disarm was called.
type watchdog struct {
	mu      sync.Mutex
	stop    func() bool
	stopped bool
}

// arm has clk call tick at once and then every period: each tick asks live, outside the lock so
// that a slow check never holds up disarm, then pings when it reports true and arms the next
// tick, both under the lock and only while the watchdog is not stopped. The next tick falls one
// period after the start of this one, so the time live takes does not stretch the interval
// between pings; a check that outlives the period arms the next tick at once, and its ping is
// late by as much as the check overran.
func (w *watchdog) arm(clk clock.Clock, period time.Duration, live func() bool, ping func()) {
	var tick func()
	tick = func() {
		w.mu.Lock()
		stopped := w.stopped
		w.mu.Unlock()
		if stopped {
			return
		}
		start := clk.Now()
		ok := live()

		w.mu.Lock()
		defer w.mu.Unlock()
		if w.stopped {
			return
		}
		if ok {
			ping()
		}
		w.stop = clk.AfterFunc(max(period-clk.Now().Sub(start), 0), tick)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	// The first tick runs at once, so the first ping is due no later than its check takes, not
	// one period plus that.
	w.stop = clk.AfterFunc(0, tick)
}

// disarm stops the watchdog for good. Once it returns no tick pings or arms another. It does
// nothing more on a watchdog that was never armed.
func (w *watchdog) disarm() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	if w.stop != nil {
		w.stop()
		// A stopped watchdog never re-arms; dropping the stop func releases the run context
		// its timer closure holds.
		w.stop = nil
	}
}
