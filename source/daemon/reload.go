package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
)

// Reloader is implemented by a Runner that applies a new configuration of type T without
// restarting. Run offers it the configuration loaded by the function given to WithReload[T]; a
// Runner that implements Reloader for another type is not offered it. A member of a Host, in a Group
// or not, is offered it the same way by UseReload[T]; what follows holds for it as for a Runner.
//
// Reload runs alongside the Runner's own work, between its Start and its Stop. It never runs at
// the same time as that Runner's Start, Stop or another Reload, except that a Reload abandoned at
// the deadline, or because shutdown began, may still be running while Stop is called, as an abandoned
// Start can.
//
// A Reload that returns an error, panics or is still running at the round's deadline is fatal to
// the run, like a failed Start: the configuration is not rolled back, the Runner is not offered it
// again and Run begins shutdown.
type Reloader[T any] interface {
	Reload(ctx context.Context, cfg T) error
}

// WithReload makes Run reload its configuration when the process receives SIGHUP. Each time, Run
// calls load once, even when no Runner implements Reloader[T], and offers the result to every
// running Runner that does, in start order, one at a time. The load and every Reload of one round
// share a single deadline: the start timeout, or the end of Run's context. A load that fails or
// does not return before the deadline rejects the configuration: no Runner is called, a Warn is
// logged, every Runner stays on the configuration it has and Run keeps running. The error may quote
// a configuration value, so the Warn carries only what host.FieldErrorAttrs returns for it: the
// reason is the Err of the EventReloadRejected an Observer gets. A Reload that
// returns an error, panics (under either PanicPolicy) or is still running at the deadline is
// fatal to the run like a failed Start: Run begins shutdown and returns the failure naming the
// Runner, ErrReloadTimeout for a Reload that overran. A deadline that passes between two Reloads
// is ErrReloadTimeout naming no Runner, logged against the Runner whose Reload is not called.
//
// A nil load is rejected by New. Given more than once, the last WithReload wins. On Windows, where
// there is no SIGHUP, a reload never fires. Without WithReload, Run subscribes to no signal.
func WithReload[T any](load func(context.Context) (T, error)) Option {
	return func(s *Supervisor) error {
		hook, err := newReloadHook(load)
		if err != nil {
			return err
		}
		s.reload = hook
		return nil
	}
}

// offerFunc offers one loaded configuration to a Runner or a member of a Host. It reports false,
// without calling anything, when that does not implement Reloader for the configuration's type, and
// otherwise true with what its Reload returned.
type offerFunc func(ctx context.Context, r any) (offered bool, err error)

// reloadHook is the load of WithReload or UseReload with its configuration type erased, so what runs
// it needs no type parameter. accepts reports whether r implements Reloader for the configuration's
// type. load loads the configuration once and returns the function that offers it.
type reloadHook struct {
	accepts func(r any) bool
	load    func(ctx context.Context) (offerFunc, error)
}

// newReloadHook returns the reloadHook of load, and an error when load is nil.
func newReloadHook[T any](load func(context.Context) (T, error)) (*reloadHook, error) {
	if load == nil {
		return nil, errors.New("daemon: reload load function must not be nil")
	}
	return &reloadHook{
		accepts: func(r any) bool {
			_, ok := r.(Reloader[T])
			return ok
		},
		load: func(ctx context.Context) (offerFunc, error) {
			cfg, err := load(ctx)
			if err != nil {
				return nil, err
			}
			return func(ctx context.Context, r any) (bool, error) {
				rl, ok := r.(Reloader[T])
				if !ok {
					return false, nil
				}
				return true, rl.Reload(ctx, cfg)
			}, nil
		},
	}, nil
}

// reloadTarget is what a reload round offers the configuration to: a Runner, or a member of a Host,
// that implements the configuration's Reloader. running reports whether it may still be offered one,
// and reload calls its Reload through offer, in the goroutine of the caller, and recovers a panic.
type reloadTarget struct {
	name    string
	running func() bool
	reload  func(ctx context.Context, offer offerFunc) outcome
}

// reloadRound is one reload round. newContext returns the context of the round, which bounds it by
// the start timeout, and the function that releases it; observe gives an Event to the Observers.
type reloadRound struct {
	hook       *reloadHook
	log        *logging.Logger
	newContext func(parent context.Context) (context.Context, context.CancelFunc)
	observe    func(ctx context.Context, e Event)
}

// run loads the configuration once and offers it, in order, to each of targets that is still
// running. The load and every Reload share one context from newContext, and each runs in its own
// goroutine that run abandons when that context ends first. A load that fails, panics or is
// abandoned rejects the configuration and calls no Reload. run returns the failure of the first
// Reload that returns an error, panics or is abandoned, and calls none after that one; it returns nil
// when every target offered the configuration took it and when ctx ended the round.
func (r reloadRound) run(ctx context.Context, targets []reloadTarget) error {
	roundCtx, cancel := r.newContext(ctx)
	defer cancel()

	r.observe(ctx, Event{Kind: EventReloadStarted})
	offer, err := r.load(roundCtx)
	if err != nil {
		if ctx.Err() == nil {
			// The error text may hold a configuration value, so only the Observers get the error.
			r.log.LogAttrs(ctx, slog.LevelWarn, msgReloadRejected, host.FieldErrorAttrs(err)...)
			r.observe(ctx, Event{Kind: EventReloadRejected, Err: err})
		}
		return nil
	}

	reloaded := make([]string, 0, len(targets))
	for _, t := range targets {
		if !t.running() {
			continue
		}
		if roundCtx.Err() != nil {
			return r.interrupted(ctx, t.name, "")
		}
		result := make(chan outcome, 1)
		go func() { result <- t.reload(roundCtx, offer) }()

		select {
		case o := <-result:
			// roundCtx may end a moment after ctx does, when its clock is not the system's.
			ended := ctx.Err() != nil || roundCtx.Err() != nil
			switch {
			case o.err == nil:
				reloaded = append(reloaded, t.name)
			case !o.isPanic() && ended && isContextErr(o.err):
				return r.interrupted(ctx, t.name, t.name)
			default:
				return r.failed(ctx, t.name, o.named(t.name))
			}
		case <-roundCtx.Done():
			return r.interrupted(ctx, t.name, t.name)
		}
	}
	r.log.LogAttrs(ctx, slog.LevelInfo, msgReloadApplied, slog.Any("runners", reloaded))
	r.observe(ctx, Event{Kind: EventReloadApplied, Runners: reloaded})
	return nil
}

// failed logs err as a reload failure of the Runner called name, gives it to the Observers as one,
// and returns it.
func (r reloadRound) failed(ctx context.Context, name string, err error) error {
	r.observe(ctx, Event{Kind: EventReloadFailed, Runner: name, Err: logProblem(ctx, r.log, msgReloadFailed, name, err)})
	return err
}

// load calls the hook's load in its own goroutine and waits for it under ctx. A load that panics is
// reported as an error carrying the panic value; one still running when ctx is done is abandoned and
// reported with the context's error.
func (r reloadRound) load(ctx context.Context) (offerFunc, error) {
	type loaded struct {
		offer offerFunc
		err   error
	}
	result := make(chan loaded, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				if cause, ok := v.(error); ok {
					result <- loaded{err: fmt.Errorf("daemon: reload load panicked: %w", cause)}
					return
				}
				result <- loaded{err: fmt.Errorf("daemon: reload load panicked: %v", v)}
			}
		}()
		offer, err := r.hook.load(ctx)
		if err != nil {
			err = fmt.Errorf("daemon: reload load: %w", err)
		}
		result <- loaded{offer: offer, err: err}
	}()

	select {
	case l := <-result:
		return l.offer, l.err
	case <-ctx.Done():
		return nil, fmt.Errorf("daemon: reload load: %w", ctx.Err())
	}
}

// interrupted returns what ends a round whose context is done: nil when ctx, the context given to
// run, is done, and otherwise ErrReloadTimeout, naming the Runner whose Reload was running when name
// is not empty. The timeout is a failure of the Runner called runner: the one whose Reload was
// running or, when the round ended between two Reloads, the one whose Reload is not called.
func (r reloadRound) interrupted(ctx context.Context, runner, name string) error {
	if ctx.Err() != nil {
		return nil
	}
	err := fmt.Errorf("daemon: %w", ErrReloadTimeout)
	if name != "" {
		err = fmt.Errorf("daemon: runner %q: %w", name, ErrReloadTimeout)
	}
	return r.failed(ctx, runner, err)
}
