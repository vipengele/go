package daemon

import (
	"context"
	"errors"

	"go.vipengele.org/host"
)

// UseUpdateGuard adds to h two Companions that guard a self-update of the binary with g, typically
// a *selfupdate.Machine of go.vipengele.org/daemon/selfupdate. It is called once for a Host, before
// Run or in a Configure step.
//
// "update-guard" calls g.Boot in its Start, once the instance lock of UseInstanceLock is held and
// UseReload has taken SIGHUP, whichever was added first, and before every other member starts but
// those with host.OrderFirst. A Boot that returns an error and no rollback is a start failure: h
// starts nothing more and Run returns the error. After a rollback h starts nothing more either, and
// Run returns an error for which RestartRequested is true, so the process exits for the restored
// binary to be started; an error Boot returns beside it is logged at Warn and left out. Boot counts
// against the start timeout: one still running when it expires fails the start with
// host.ErrStartTimeout.
//
// "update-confirm" calls g.Confirm once, at host.EventReady, after UseSystemd has sent READY=1 and
// UseWindowsService has passed the running status on, so neither waits for it. Confirm runs on the
// goroutine of the Host, which handles nothing else until it returns. An error of it is logged at
// Error and h keeps running. Confirm is never called when h fails to start, stops before
// host.EventReady or dropped a batch of members.
//
// A nil g is a start failure.
func UseUpdateGuard(h *host.Host, g UpdateGuard) {
	observed := observedGuard{g: g, observe: hostObserver(h)}
	boot := &bootCompanion{Service: idle("update-guard"), h: h, g: observed}
	if g == nil {
		boot.err = errors.New("daemon: nil update guard")
	}
	h.Add(boot, &confirmCompanion{Service: idle("update-confirm"), h: h, g: observed})
}

// bootCompanion is the Companion of UseUpdateGuard that boots the guard. Start returns err when it
// is set, and calls nothing.
type bootCompanion struct {
	host.Service
	h   *host.Host
	g   UpdateGuard
	err error
}

// Companion returns true.
func (*bootCompanion) Companion() bool { return true }

// Order returns orderUpdateBoot.
func (*bootCompanion) Order() int { return orderUpdateBoot }

// Start boots the guard. The Service starts first because it refuses to once Stop was called, which
// may overtake Start: the instance lock may then be released, and Boot must not run without it.
func (b *bootCompanion) Start(ctx context.Context) error {
	if b.err != nil {
		return b.err
	}
	if err := b.Service.Start(ctx); err != nil {
		return err
	}
	return bootUpdate(ctx, b.g, b.h.Logger())
}

// confirmCompanion is the Companion of UseUpdateGuard that confirms the update. Its Order puts it
// after the other companions among the Observers, which are called in start order.
type confirmCompanion struct {
	host.Service
	h *host.Host
	g UpdateGuard
}

// Companion returns true.
func (*confirmCompanion) Companion() bool { return true }

// Order returns orderUpdateConfirm.
func (*confirmCompanion) Order() int { return orderUpdateConfirm }

// Observe confirms the update at host.EventReady.
func (c *confirmCompanion) Observe(ctx context.Context, e host.Event) {
	if e.Kind == host.EventReady {
		confirmUpdate(ctx, c.g, c.h.Logger())
	}
}
