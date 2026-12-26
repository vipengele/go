package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"go.vipengele.org/commons/logging"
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
// "update-confirm" calls g.Confirm once, as soon as host.EventReady has come and every member of
// h.Status is running or completed, after UseSystemd has sent READY=1 and UseWindowsService has passed
// the running status on, so neither waits for it. A member that is waiting (host.Waiting) holds it
// back, for as long as it waits. Confirm runs in a goroutine of the Companion, so h handles exits and
// stops meanwhile. An error or a panic of it is logged at Error and h keeps running. Confirm is never
// called when h fails to start, stops before that point or dropped a batch of members, nor once a
// member has failed, a panic isolated under host.PanicIsolate included: the update then stays pending
// for the next boot. A failure after Confirm is an ordinary crash, and rolls nothing back.
//
// A stop of h that comes after that point still has the update confirmed, since one left
// pending is rolled back in the end. "update-confirm" is stopped before the members started before it,
// which wait for a Confirm still running; one a Task adds later starts after it and is stopped first.
// The context of that Confirm is cancelled one second after the Companion's Stop began, or at the end
// of the grace period when that comes first. A Confirm that ignores its context uses up the grace
// period and is then abandoned, with host.ErrStopTimeout.
//
// "update-guard" calls g.UncountBoot when h stops for no failure while a member is waiting and none has
// failed, a member that ends for a restart (RestartRequested) being no failure: a build that waits for something outside it, stopped by an operator, has proved nothing
// either way, so its boot is no attempt. It is called as the stop phase begins, in a goroutine, once
// Boot has returned without an error or a rollback, and its context is cancelled one second after it is
// called, or at the end of the grace period when that comes first. The instance
// lock is not released, and Run does not return, before it has returned, past the end of the grace
// period too. An error or a panic of it is logged at Error. A process that is killed takes no attempt
// back.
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
	// has returned or panicked. counted is set once it has returned without an error or a rollback, and
	// uncounted, nil until a stop is to take the attempt back, closes once that is over.
	mu        sync.Mutex
	stopping  bool
	booted    chan struct{}
	counted   bool
	uncounted chan struct{}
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
	if err := bootUpdate(ctx, b.g, b.h.Logger()); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.counted = true
	return nil
}

// Observe keeps Boot from beginning once the stop phase has, takes the attempt back when that phase
// ends a wait, and has the Host wait for a Boot or an UncountBoot still running before it stops the
// members started earlier, the instance lock among them. The Host waits
// for Observe whatever is left of the grace period, but not for Stop or a pending Start. No lock is
// held during the wait, since Boot gives its outcome to every Observer, this one included.
//
// A member of a Group may have the name too. One stopped before the stop phase is ignored, and in
// that phase the Host stops this Companion first when Boot is still running, as nothing started
// after it.
func (b *bootCompanion) Observe(ctx context.Context, e host.Event) {
	switch {
	case e.Kind == host.EventStopping:
		if booted := b.refuse(); booted != nil && noFailure(e.Err) && onlyWaits(b.h.Status()) {
			b.uncount(ctx, booted)
		}
	case e.Kind == host.EventMemberStopping && e.Member == b.Name():
		b.mu.Lock()
		stopping, booted, uncounted := b.stopping, b.booted, b.uncounted
		b.mu.Unlock()
		if stopping && booted != nil {
			<-booted
		}
		if uncounted != nil {
			<-uncounted
		}
	}
}

// noFailure reports whether err, why something ended, is nil or a requested restart.
func noFailure(err error) bool { return err == nil || RestartRequested(err) }

// onlyWaits reports whether a member is waiting and none has failed.
func onlyWaits(members []host.MemberStatus) bool {
	waits := false
	for _, m := range members {
		switch m.Status.State {
		case host.StateFailed:
			if !noFailure(m.Status.Err) {
				return false
			}
		case host.StateWaiting:
			waits = true
		}
	}
	return waits
}

// uncount has the guard take the attempt of this boot back once booted has closed, if it counted one,
// under a context that ends after updateStopMargin or with ctx, that of the grace period.
func (b *bootCompanion) uncount(ctx context.Context, booted <-chan struct{}) {
	done := make(chan struct{})
	b.mu.Lock()
	b.uncounted = done
	b.mu.Unlock()
	go func() {
		defer close(done)
		<-booted
		b.mu.Lock()
		counted := b.counted
		b.mu.Unlock()
		if !counted {
			return
		}
		ctx, cancel := withDeadline(b.h.Clock(), ctx, updateStopMargin)
		defer cancel()
		callGuard(ctx, b.h.Logger(), b.Name(), func(log *logging.Logger) { uncountBoot(ctx, b.g, log) })
	}()
}

// callGuard runs call and logs a panic of it under member, which as an exit of the Companion of that
// name would be a failure of the Host.
func callGuard(ctx context.Context, log *logging.Logger, member string, call func(*logging.Logger)) {
	o := guard(member, func() error {
		call(log)
		return nil
	})
	if o.err != nil {
		logMember(ctx, log, slog.LevelError, msgMemberPanicked, member, o.err)
	}
}

// refuse keeps a Boot that has not begun from beginning, and returns booted, nil when it has not.
func (b *bootCompanion) refuse() (booted <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopping = true
	return b.booted
}

// Stop ends the Companion. A Start that comes after it does not boot.
func (b *bootCompanion) Stop(ctx context.Context) error {
	b.refuse()
	return b.Service.Stop(ctx)
}

// updateStopMargin is how long a stop lets a guard run before its context is cancelled: a Confirm from
// when the Stop of the "update-confirm" Companion begins, whose return the members started before it
// wait for to be stopped, and an UncountBoot from when it is called.
const updateStopMargin = time.Second

// confirmCompanion is the Companion of UseUpdateGuard that confirms the update. The embedded Service
// runs watch. Its Order puts it after the other companions among the Observers, which are called in
// start order.
type confirmCompanion struct {
	host.Service
	h *host.Host
	g UpdateGuard

	// proved closes once the update is to be confirmed, and expired once a Confirm still running is to
	// end.
	proved  chan struct{}
	expired chan struct{}

	// mu guards the fields below, which record that host.EventReady came and that nothing more can
	// prove the update, as it has been or the Host stops.
	mu      sync.Mutex
	ready   bool
	settled bool
}

func newConfirmCompanion(h *host.Host, g UpdateGuard) *confirmCompanion {
	c := &confirmCompanion{h: h, g: g, proved: make(chan struct{}), expired: make(chan struct{})}
	c.Service = host.NewService("update-confirm", c.watch)
	return c
}

// Companion returns true.
func (*confirmCompanion) Companion() bool { return true }

// Order returns orderUpdateConfirm.
func (*confirmCompanion) Order() int { return orderUpdateConfirm }

// Observe lets watch confirm the update once host.EventReady has come and every member is running or
// completed. Members report concurrently, so it reads the latest of them all: whichever event comes
// last finds them so.
func (c *confirmCompanion) Observe(_ context.Context, e host.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch e.Kind {
	case host.EventReady:
		c.ready = true
	case host.EventMemberStatus:
	case host.EventStopping:
		c.settled = true
	default:
		return
	}
	if c.ready && !c.settled && allWork(c.h.Status()) {
		c.settled = true
		close(c.proved)
	}
}

// allWork reports whether every member is running or completed.
func allWork(members []host.MemberStatus) bool {
	return !slices.ContainsFunc(members, func(m host.MemberStatus) bool {
		return m.Status.State != host.StateRunning && m.Status.State != host.StateCompleted
	})
}

// Stop waits for a Confirm still running, whose context ends after updateStopMargin or with ctx.
func (c *confirmCompanion) Stop(ctx context.Context) error {
	margin, cancel := withDeadline(c.h.Clock(), ctx, updateStopMargin)
	defer cancel()
	context.AfterFunc(margin, func() { close(c.expired) })
	return c.Service.Stop(ctx)
}

// watch is the run of the Companion: it confirms the update once it is proved, then stays idle until
// ctx, which Stop cancels, is done. A Host left with only companions stops as soon as it is ready, so
// a proved update is confirmed even when ctx is done too.
func (c *confirmCompanion) watch(ctx context.Context, report func(host.Status)) error {
	report(host.Running())
	select {
	case <-c.proved:
	case <-ctx.Done():
		if !closed(c.proved) {
			return nil
		}
	}
	c.confirm(context.WithoutCancel(ctx))
	<-ctx.Done()
	return nil
}

// confirm confirms the update under a context that ends once expired closes.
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
	callGuard(ctx, c.h.Logger(), c.Name(), func(log *logging.Logger) { confirmUpdate(ctx, c.g, log) })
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

// UncountBoot gives no event: the update stays as it was.
func (o observedGuard) UncountBoot(ctx context.Context) error { return o.g.UncountBoot(ctx) }
