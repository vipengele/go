package host

import (
	"context"
	"log"
	"log/slog"

	"go.vipengele.org/commons/execctx"
)

// startRoot does what a default Host does for the process: it starts the static root and, first
// thing under it, makes the logger of h slog's default. A Secondary Host does neither.
//
// The default is set by the initialiser, which only the Start that wins the root calls, so a Host
// that finds the root started leaves the process its logger. A logger that writes through slog's
// default, as logging.Default() and a logger wrapping slog's initial handler do, is not installed:
// as that default, it would write to itself, without end or into a deadlock.
//
// slog.SetDefault also points the log package at the logger. Only a logger of logging.New, which has
// a Writer, with no downstream handler keeps that: beneath or beside the handler of any other may sit
// one that writes through the log package, as slog's initial handler does, and its first record would
// deadlock. For such a logger the log package keeps its flags and its output, which it writes to
// through a writer that redacts by the rules of the logger and never enters its handler.
//
// When the user's initialiser fails or panics, the logger is taken out again before Start gives up
// the root, so that this never undoes what another Host, starting the root next, installed.
//
// SetDefault redirects the log package before it can be given its output back, so a log or slog call
// from another goroutine in that instant enters the logger's handler. When a handler beneath or
// beside it writes through the log package, that call deadlocks holding the log package's lock, and
// startRoot with it.
func (h *Host) startRoot() error {
	if h.tree.secondary {
		return nil
	}
	return execctx.Start(func(ctx context.Context) error {
		started := false
		if l := h.Logger(); !l.FollowsDefault() {
			restore := saveDefaultLogger()
			defer func() {
				if !started {
					restore()
				}
			}()
			restoreLog := saveLogPackage()
			slog.SetDefault(slog.New(l.Handler()))
			if l.Writer() == nil || l.HasDownstream() {
				restoreLog()
				log.SetOutput(l.RedactingWriter(log.Writer()))
			}
		}
		if h.tree.initialiser != nil {
			if err := h.tree.initialiser(ctx); err != nil {
				return err
			}
		}
		started = true
		return nil
	}, execctx.WithServiceName(h.tree.serviceName))
}

// saveDefaultLogger returns a function that sets slog's default, and the output and flags of the log
// package, to what they are now. slog.SetDefault points the log package at the handler it is given
// and clears its flags, except for slog's initial handler, which leaves both alone. So the log
// package is restored too, and last.
func saveDefaultLogger() (restore func()) {
	logger, restoreLog := slog.Default(), saveLogPackage()
	return func() {
		slog.SetDefault(logger)
		restoreLog()
	}
}

// saveLogPackage returns a function that sets the output and flags of the log package to what they
// are now.
func saveLogPackage() (restore func()) {
	writer, flags := log.Writer(), log.Flags()
	return func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
	}
}

// execute runs fn under a new child of the static root, or of the node ctx holds when no root is
// started. Members outlive the operation that ran them, so under the root they have no Correlation
// ID, whatever ctx holds.
func execute(ctx context.Context, fn func(context.Context) error, opts ...execctx.Option) error {
	// rooted tells a root that is not started from an error of fn that wraps ErrNotStarted, which
	// must not run fn a second time.
	rooted := false
	err := execctx.ExecuteRoot(ctx, func(ctx context.Context) error {
		rooted = true
		return fn(ctx)
	}, opts...)
	if !rooted {
		return execctx.Execute(ctx, fn, opts...)
	}
	return err
}

// openNode returns a context that carries the values of ctx, but not its cancellation, and holds the
// node execute runs a function under. The node stays open, taking properties, until closeNode is
// called, once.
func openNode(ctx context.Context, opts ...execctx.Option) (node context.Context, closeNode func()) {
	entered, left := make(chan context.Context), make(chan struct{})
	go func() {
		_ = execute(context.WithoutCancel(ctx), func(ctx context.Context) error {
			entered <- ctx
			<-left
			return nil
		}, opts...)
	}()
	return <-entered, func() { close(left) }
}

// nodeContext is a context that ends as Context does and carries the values of node before its own,
// so that one node reaches the start, the watch and the stop of a Group. node has no cancellation,
// so context.Cause finds that of Context.
type nodeContext struct {
	context.Context
	node context.Context
}

// Value returns the value of key in node, or else in the Context.
func (c nodeContext) Value(key any) any {
	if v := c.node.Value(key); v != nil {
		return v
	}
	return c.Context.Value(key)
}
