package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"runtime/debug"
	"syscall"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon/internal/urlredact"
	"go.vipengele.org/host"
)

// Reloader is implemented by a member of a Host, in a Group or not, that applies a new
// configuration of type T without restarting. UseReload[T] offers it the configuration its load
// returns; a member that implements Reloader for another type is not offered it.
//
// Reload runs alongside the member's own work, between its Start and its Stop. It never runs at
// the same time as that member's Start, Stop or another Reload, except that a Reload abandoned at
// the deadline, or because shutdown began, may still be running while Stop is called, as an abandoned
// Start can.
//
// A Reload that returns an error, panics or is still running at the round's deadline is fatal to
// the run: the configuration is not rolled back, the member is not offered it again and the Host
// stops.
type Reloader[T any] interface {
	Reload(ctx context.Context, cfg T) error
}

// The messages of the records about a reload. A round ends with one record, or none when a stop of
// the Host ends it: msgReloadRejected at Warn, with no "member", for a configuration the load failed
// to produce, carrying the attrs of loaded and what host.FieldErrorAttrs returns for the load's
// error, and never the text of that error or a panic value, which may quote a configuration value;
// msgReloadApplied at Info, with the names of the members whose Reload took it under "members", once
// every member offered it has taken it; or the Error record of the Reload failure that stops the
// Host, msgReloadFailed or msgMemberPanicked, naming its member under "member" with the error under
// "err", its URL credentials stripped by urlredact.Error. msgReloadWaiting, at Warn with no
// attributes, is for a SIGHUP received before host.EventReady.
const (
	msgReloadFailed   = "member reload failed"
	msgReloadRejected = "reload rejected"
	msgReloadApplied  = "reload applied"
	msgReloadWaiting  = "reload waits until the host is ready"
)

// offerFunc offers one loaded configuration to a member of a Host. It reports false,
// without calling anything, when that does not implement Reloader for the configuration's type, and
// otherwise true with what its Reload returned.
type offerFunc func(ctx context.Context, r any) (offered bool, err error)

// reloadHook is the load of UseReload with its configuration type erased, so what runs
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

// reloadTarget is what a reload round offers the configuration to: a member of a Host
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
	observe    func(ctx context.Context, e host.Event)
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

	r.observe(ctx, host.Event{Kind: host.EventReloadStarted})
	l := r.load(roundCtx)
	if l.err != nil {
		if ctx.Err() == nil {
			// The error text may hold a configuration value, so only the Observers get the error.
			r.log.LogAttrs(ctx, slog.LevelWarn, msgReloadRejected, append(l.attrs, host.FieldErrorAttrs(l.err)...)...)
			r.observe(ctx, host.Event{Kind: host.EventReloadRejected, Err: l.err})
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
		go func() { result <- t.reload(roundCtx, l.offer) }()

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
	r.log.LogAttrs(ctx, slog.LevelInfo, msgReloadApplied, slog.Any("members", reloaded))
	r.observe(ctx, host.Event{Kind: host.EventReloadApplied, Members: reloaded})
	return nil
}

// failed logs err as a reload failure of the member called name, gives it to the Observers as one,
// and returns it.
func (r reloadRound) failed(ctx context.Context, name string, err error) error {
	r.observe(ctx, host.Event{Kind: host.EventReloadFailed, Member: name, Err: logProblem(ctx, r.log, msgReloadFailed, name, err)})
	return err
}

// The attributes of a rejected reload that say why the load failed, and the values of attrCause.
const (
	attrCause     = "cause"
	attrErrorType = "error_type"
	attrPanicType = "panic_type"
	attrOp        = "op"
	attrErrno     = "errno"

	causeError   = "error"
	causePanic   = "panic"
	causeTimeout = "timeout"
)

// loaded is what a load came to: the offer of its configuration, or its err, with the attrs that
// classify err in the log without its text or a panic value.
type loaded struct {
	offer offerFunc
	err   error
	attrs []slog.Attr
}

// load calls the hook's load in its own goroutine and waits for it under ctx. A load that panics is
// reported as an error carrying the panic value; one still running when ctx is done is abandoned and
// reported with the context's error. One that returns a context error once ctx is done overran too.
func (r reloadRound) load(ctx context.Context) loaded {
	timeout := []slog.Attr{slog.String(attrCause, causeTimeout)}
	result := make(chan loaded, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				attrs := []slog.Attr{slog.String(attrCause, causePanic), slog.String(attrPanicType, fmt.Sprintf("%T", v))}
				if cause, ok := v.(error); ok {
					result <- loaded{err: fmt.Errorf("daemon: reload load panicked: %w", cause), attrs: attrs}
					return
				}
				result <- loaded{err: fmt.Errorf("daemon: reload load panicked: %v", v), attrs: attrs}
			}
		}()
		offer, err := r.hook.load(ctx)
		if err == nil {
			result <- loaded{offer: offer}
			return
		}
		attrs := timeout
		if ctx.Err() == nil || !isContextErr(err) {
			attrs = loadErrorAttrs(err)
		}
		result <- loaded{err: fmt.Errorf("daemon: reload load: %w", err), attrs: attrs}
	}()

	select {
	case l := <-result:
		return l
	case <-ctx.Done():
		return loaded{err: fmt.Errorf("daemon: reload load: %w", ctx.Err()), attrs: timeout}
	}
}

// loadErrorAttrs classifies err, which a load returned: its type and, for an *fs.PathError, the
// operation and the system's error. The path is left out, since the path of a file the
// configuration names is a configuration value.
func loadErrorAttrs(err error) []slog.Attr {
	attrs := []slog.Attr{slog.String(attrCause, causeError), slog.String(attrErrorType, errorType(err))}
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) {
		return attrs
	}
	attrs = append(attrs, slog.String(attrOp, pathErr.Op))
	var errno syscall.Errno
	if errors.As(pathErr.Err, &errno) {
		attrs = append(attrs, slog.String(attrErrno, errno.Error()))
	}
	return attrs
}

// errorType names the type of the first error in the chain of err that is not a generic wrapper
// (errors.New, fmt.Errorf and errors.Join results), following a joined or multiply wrapped error
// through its first error only. A chain of generic errors only is named by the type of err itself.
func errorType(err error) string {
	for e := err; e != nil; {
		switch name := fmt.Sprintf("%T", e); name {
		case "*errors.errorString", "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		default:
			return name
		}
		switch u := e.(type) { //nolint:errorlint // walks the chain itself
		case interface{ Unwrap() error }:
			e = u.Unwrap()
		case interface{ Unwrap() []error }:
			e = nil
			if errs := u.Unwrap(); len(errs) > 0 {
				e = errs[0]
			}
		default:
			e = nil
		}
	}
	return fmt.Sprintf("%T", err)
}

// interrupted returns what ends a round whose context is done: nil when ctx, the context given to
// run, is done, and otherwise ErrReloadTimeout, naming the member whose Reload was running when name
// is not empty. The timeout is a failure of the member called member: the one whose Reload was
// running or, when the round ended between two Reloads, the one whose Reload is not called.
func (r reloadRound) interrupted(ctx context.Context, member, name string) error {
	if ctx.Err() != nil {
		return nil
	}
	err := fmt.Errorf("daemon: %w", ErrReloadTimeout)
	if name != "" {
		err = fmt.Errorf("daemon: member %q: %w", name, ErrReloadTimeout)
	}
	return r.failed(ctx, member, err)
}

// outcome is what a call into code of the daemon came to: the error it returned, or, with panicked
// set, the *host.PanicError recovered from it.
type outcome struct {
	err      error
	panicked bool
}

// isPanic reports whether the outcome is a recovered panic or an error carrying a *host.PanicError.
func (o outcome) isPanic() bool {
	var pe *host.PanicError
	return o.panicked || errors.As(o.err, &pe)
}

// named returns the error of the outcome naming the member called name. A panic, which already names
// it, is returned as it is.
func (o outcome) named(name string) error {
	if o.isPanic() {
		return o.err
	}
	return fmt.Errorf("daemon: member %q: %w", name, o.err)
}

// guard calls f, a method of the member called name, and returns its outcome. A panic in f is
// recovered into a *host.PanicError carrying the panic value and the stack of the panicking goroutine,
// so guard must run in the goroutine that calls f.
func guard(name string, f func() error) (o outcome) {
	defer func() {
		if v := recover(); v != nil {
			o = outcome{err: &host.PanicError{Member: name, Value: v, Stack: debug.Stack()}, panicked: true}
		}
	}()
	return outcome{err: f()}
}

// isContextErr reports whether err only reports the end of a context.
func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// logMember logs msg at level about the member called name, with err when it is not nil.
func logMember(ctx context.Context, log *logging.Logger, level slog.Level, msg, name string, err error) {
	if err == nil {
		log.LogAttrs(ctx, level, msg, slog.String("member", name))
		return
	}
	log.LogAttrs(ctx, level, msg, slog.String("member", name), slog.Any("err", urlredact.Error(err)))
}

// logProblem logs err, a problem of the member called name, at Error: as msgMemberPanicked when it
// carries a *host.PanicError, and with msg otherwise. It returns err.
func logProblem(ctx context.Context, log *logging.Logger, msg, name string, err error) error {
	var pe *host.PanicError
	if errors.As(err, &pe) {
		msg = msgMemberPanicked
	}
	logMember(ctx, log, slog.LevelError, msg, name, err)
	return err
}
