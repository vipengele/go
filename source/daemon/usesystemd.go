package daemon

import (
	"context"
	"sync/atomic"

	"go.vipengele.org/daemon/systemd"
	"go.vipengele.org/host"
)

// UseSystemd adds to h a Companion, called "systemd", that speaks the systemd notification protocol,
// with the environment of h.LookupEnv. It is called once for a Host.
//
// It sends READY=1 on host.EventReady, so once every member has started and no Task is left that
// could add another, and STOPPING=1 as the stop phase begins, before any member's Stop. It starts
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
