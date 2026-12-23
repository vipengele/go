package execctx

import (
	"context"
	"errors"
	"sync/atomic"

	"go.vipengele.org/commons/execctx/internal/roothook"
)

// ErrStarted is returned by Start when the static root is started, or another Start is running
// its initialiser.
var ErrStarted = errors.New("execctx: the root is already started")

// ErrNotStarted is returned by ExecuteRoot when no Start has succeeded.
var ErrNotStarted = errors.New("execctx: the root is not started")

// staticRoot holds the root of the process. claimed is true from the moment one Start wins until
// that Start fails, so initialisers never overlap; node is set only once the root is frozen, so
// no reader sees a root that can still change.
type staticRoot struct {
	claimed atomic.Bool
	node    atomic.Pointer[node]
}

//nolint:gochecknoglobals // a process has one root, reached by code that is handed no context holding it
var root staticRoot

func init() { roothook.Reset = root.reset }

// reset returns r to unstarted. node is cleared before the claim is given up, so a Start that
// follows is not undone.
func (r *staticRoot) reset() {
	r.node.Store(nil)
	r.claimed.Store(false)
}

// Start creates the static root of the process, runs initialise under a context holding it and
// then freezes its properties: a later Set on the root is dropped, from a goroutine initialise
// left running included. initialise may be nil. Call it once, at the process's entry point.
//
// Start returns ErrStarted when the root is started or being started. When initialise fails,
// Start returns its error and the root stays unstarted, so Start may be called again; the same
// holds when initialise panics.
func Start(initialise func(context.Context) error, opts ...Option) error {
	if !root.claimed.CompareAndSwap(false, true) {
		return ErrStarted
	}
	// Deferred so that a panic in initialise, an option or a clock gives up the claim too.
	defer func() {
		if root.node.Load() == nil {
			root.claimed.Store(false)
		}
	}()

	ctx := context.Background() //nolint:forbidigo // the static root belongs to the process and has no caller's context
	n := start(nil, "", resolve(ctx, opts))
	if initialise != nil {
		if err := initialise(with(ctx, n)); err != nil {
			return err
		}
	}
	n.freeze()
	root.node.Store(n)
	return nil
}

// ExecuteRoot runs fn under a new child of the static root and closes the child when fn returns
// or panics. It returns what fn returns, and ErrNotStarted without running fn when the root is not
// started.
//
// The context fn receives keeps every value, a security context included, the cancellation and
// the deadline of ctx. Only the node differs: fn reads no property, service name, clock or
// Correlation ID of the node ctx holds. The child has no Correlation ID, as the root has none.
func ExecuteRoot(ctx context.Context, fn func(context.Context) error, opts ...Option) error {
	r := root.node.Load()
	if r == nil {
		return ErrNotStarted
	}
	n := start(r, "", resolve(with(ctx, r), opts))
	defer n.end()
	return fn(with(ctx, n))
}
