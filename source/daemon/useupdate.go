package daemon

import (
	"context"
	"errors"
	"log/slog"
	"time"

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
// UseWindowsService has passed the running status on, so neither waits for it. Confirm runs in a
// goroutine of the Companion, so h handles exits and stops meanwhile. An error or a panic of it is
// logged at Error and h keeps running. Confirm is never called when h fails to start, stops before
// host.EventReady or dropped a batch of members.
//
// A stop of h that comes after host.EventReady still has the update confirmed, since one left
// pending is rolled back in the end. "update-confirm" is stopped before the other members, which wait
// for a Confirm still running: its context is cancelled one second after the Companion's Stop began,
// or at the end of the grace period when that comes first. A Confirm that ignores its context uses
// up the grace period and is then abandoned, with host.ErrStopTimeout.
//
// A nil g is a start failure.
func UseUpdateGuard(h *host.Host, g UpdateGuard) {
	observed := observedGuard{g: g, observe: hostObserver(h)}
	boot := &bootCompanion{Service: idle("update-guard"), h: h, g: observed}
	if g == nil {
		boot.err = errors.New("daemon: nil update guard")
	}
	h.Add(boot, newConfirmCompanion(h, observed))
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

// confirmStopMargin is how long after its Stop began the "update-confirm" Companion lets a Confirm
// run before it cancels its context. The other members are not stopped before that Confirm returns.
const confirmStopMargin = time.Second

// confirmCompanion is the Companion of UseUpdateGuard that confirms the update. The embedded Service
// runs watch. Its Order puts it after the other companions among the Observers, which are called in
// start order.
type confirmCompanion struct {
	host.Service
	h *host.Host
	g UpdateGuard

	// ready closes at host.EventReady, and expired once a Confirm still running is to end.
	ready   chan struct{}
	expired chan struct{}
}

func newConfirmCompanion(h *host.Host, g UpdateGuard) *confirmCompanion {
	c := &confirmCompanion{h: h, g: g, ready: make(chan struct{}), expired: make(chan struct{})}
	c.Service = host.NewService("update-confirm", c.watch)
	return c
}

// Companion returns true.
func (*confirmCompanion) Companion() bool { return true }

// Order returns orderUpdateConfirm.
func (*confirmCompanion) Order() int { return orderUpdateConfirm }

// Observe lets watch confirm the update at host.EventReady.
func (c *confirmCompanion) Observe(_ context.Context, e host.Event) {
	if e.Kind == host.EventReady {
		close(c.ready)
	}
}

// Stop waits for a Confirm still running, whose context ends after confirmStopMargin or with ctx.
func (c *confirmCompanion) Stop(ctx context.Context) error {
	margin, cancel := withDeadline(c.h.Clock(), ctx, confirmStopMargin)
	defer cancel()
	context.AfterFunc(margin, func() { close(c.expired) })
	return c.Service.Stop(ctx)
}

// watch is the run of the Companion: it confirms the update once the Host is ready, then stays idle
// until ctx, which Stop cancels, is done. A Host left with only companions stops as soon as it is
// ready, so a ready Host has its update confirmed even when ctx is done too.
func (c *confirmCompanion) watch(ctx context.Context) error {
	select {
	case <-c.ready:
	case <-ctx.Done():
		if !closed(c.ready) {
			return nil
		}
	}
	c.confirm(context.WithoutCancel(ctx))
	<-ctx.Done()
	return nil
}

// confirm confirms the update under a context that ends once expired closes, and logs a panic of the
// guard, which as an exit of the Companion would be a failure of the Host.
func (c *confirmCompanion) confirm(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-c.expired:
			cancel()
		case <-ctx.Done():
		}
	}()
	log := c.h.Logger()
	o := guard(c.Name(), func() error {
		confirmUpdate(ctx, c.g, log)
		return nil
	})
	if o.err != nil {
		logRunner(ctx, log, slog.LevelError, msgPanicked, c.Name(), o.err)
	}
}
