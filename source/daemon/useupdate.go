package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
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
// A stop of h cancels the context of a Boot still running and waits for that Boot to return, past
// the end of the grace period too: before then neither is the instance lock released nor does Run
// return, so no other instance runs, and the process does not exit, in the middle of a rollback. A
// Boot that never returns therefore keeps the process up. Only the second signal of host.UseSignals
// has Run return without it.
//
// "update-confirm" calls g.Confirm once, at host.EventReady, after UseSystemd has sent READY=1 and
// UseWindowsService has passed the running status on, so neither waits for it. Confirm runs in a
// goroutine of the Companion, so h handles exits and stops meanwhile. An error or a panic of it is
// logged at Error and h keeps running. Confirm is never called when h fails to start, stops before
// host.EventReady or dropped a batch of members.
//
// A stop of h that comes after host.EventReady still has the update confirmed, since one left
// pending is rolled back in the end. "update-confirm" is stopped before the members started before it,
// which wait for a Confirm still running; one a Task adds later starts after it and is stopped first.
// The context of that Confirm is cancelled one second after the Companion's Stop began, or at the end
// of the grace period when that comes first. A Confirm that ignores its context uses up the grace
// period and is then abandoned, with host.ErrStopTimeout.
//
// The Observers get the update events with a context that is never cancelled, in the stop phase too,
// where that of the Host's own events is the grace period's.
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

	// mu guards the fields below. booted is nil until Boot is about to be called, and closes once it
	// has returned or panicked.
	mu       sync.Mutex
	stopping bool
	booted   chan struct{}
}

// Companion returns true.
func (*bootCompanion) Companion() bool { return true }

// Order returns orderUpdateBoot.
func (*bootCompanion) Order() int { return orderUpdateBoot }

// Start boots the guard, unless the stop has begun, which may overtake Start: the instance lock may
// then be released, and Boot must not run without it.
func (b *bootCompanion) Start(ctx context.Context) error {
	if b.err != nil {
		return b.err
	}
	if err := b.boot(ctx); err != nil {
		return err
	}
	return b.Service.Start(ctx)
}

func (b *bootCompanion) boot(ctx context.Context) error {
	b.mu.Lock()
	if b.stopping {
		b.mu.Unlock()
		return fmt.Errorf("daemon: %q: stopped before start: %w", b.Name(), context.Canceled)
	}
	booted := make(chan struct{})
	b.booted = booted
	b.mu.Unlock()
	defer close(booted)
	return bootUpdate(ctx, b.g, b.h.Logger())
}

// Observe keeps Boot from beginning once the stop phase has, and has the Host wait for one still
// running before it stops the members started earlier, the instance lock among them. The Host waits
// for Observe whatever is left of the grace period, but not for Stop or a pending Start. No lock is
// held during the wait, since Boot gives its outcome to every Observer, this one included.
//
// A member of a Group may have the name too. One stopped before the stop phase is ignored, and in
// that phase the Host stops this Companion first when Boot is still running, as nothing started
// after it.
func (b *bootCompanion) Observe(_ context.Context, e host.Event) {
	switch {
	case e.Kind == host.EventStopping:
		b.refuse()
	case e.Kind == host.EventMemberStopping && e.Member == b.Name():
		b.mu.Lock()
		stopping, booted := b.stopping, b.booted
		b.mu.Unlock()
		if stopping && booted != nil {
			<-booted
		}
	}
}

// refuse keeps a Boot that has not begun from beginning.
func (b *bootCompanion) refuse() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopping = true
}

// Stop ends the Companion. A Start that comes after it does not boot.
func (b *bootCompanion) Stop(ctx context.Context) error {
	b.refuse()
	return b.Service.Stop(ctx)
}

// confirmStopMargin is how long after its Stop began the "update-confirm" Companion lets a Confirm
// run before it cancels its context. The members started before the Companion are not stopped before
// that Confirm returns.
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
		logMember(ctx, log, slog.LevelError, msgMemberPanicked, c.Name(), o.err)
	}
}

// observedGuard is an UpdateGuard that gives the outcome of each Boot and Confirm of g to observe.
type observedGuard struct {
	g       UpdateGuard
	observe func(ctx context.Context, e host.Event)
}

func (o observedGuard) Boot(ctx context.Context) (bool, error) {
	rolledBack, err := o.g.Boot(ctx)
	kind := host.EventUpdateBooted
	if rolledBack {
		kind = host.EventUpdateRolledBack
	}
	o.observe(ctx, host.Event{Kind: kind, Err: err})
	return rolledBack, err
}

func (o observedGuard) Confirm(ctx context.Context) error {
	err := o.g.Confirm(ctx)
	o.observe(ctx, host.Event{Kind: host.EventUpdateConfirmed, Err: err})
	return err
}
