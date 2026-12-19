package logging

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
)

// downstreams is the list of downstream handlers every [Logger] derived from one built Logger
// shares. It only grows, so a snapshot of it stays valid while handlers are added. It is safe for
// concurrent use.
type downstreams struct {
	mu sync.RWMutex
	hs []slog.Handler
}

// add appends h, or the handler beneath its enrichment when h is the handler of a [Logger].
func (d *downstreams) add(h slog.Handler) {
	h = unwrapExecctx(h)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hs = append(d.hs, h)
}

// list returns the handlers added so far.
func (d *downstreams) list() []slog.Handler {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.hs[:len(d.hs):len(d.hs)]
}

// derivation is one WithAttrs or WithGroup call a [fanout] replays on a handler it did not have
// when the call was made: a downstream handler added later, or the [slog] default at the time of a
// record.
type derivation struct {
	attrs []slog.Attr
	group string
}

// apply returns h with every derivation of ds applied, in order.
func apply(h slog.Handler, ds []derivation) slog.Handler {
	for _, d := range ds {
		if d.group != "" {
			h = h.WithGroup(d.group)
		} else {
			h = h.WithAttrs(d.attrs)
		}
	}
	return h
}

// fanout is the [slog.Handler] beneath a Logger's redacting handler. It hands each record, already
// redacted, to next and to every downstream handler that is enabled for its level.
type fanout struct {
	// next is the handler the Logger writes through, with every derivation applied. A nil next is
	// the handler of [slog.Default] at the time of each call, with ds applied then.
	next slog.Handler
	// ds holds every derivation since the Logger was built, replayed on each downstream handler.
	ds   []derivation
	down *downstreams
	// cache holds the downstream handlers with ds applied, in the order of down.
	cache *derivedCache
}

// derivedCache holds the downstream handlers of a [fanout] with its derivations applied. It only
// grows, as down does.
type derivedCache struct {
	mu sync.Mutex
	hs []slog.Handler
}

func newFanout(next slog.Handler, down *downstreams) *fanout {
	return &fanout{next: next, down: down, cache: &derivedCache{}}
}

// target returns the handler the record is written through. A [slog] default whose handler is
// that of a [Logger] is entered beneath its enrichment.
func (f *fanout) target() slog.Handler {
	if f.next != nil {
		return f.next
	}
	return apply(unwrapExecctx(slog.Default().Handler()), f.ds)
}

// derived returns every downstream handler with f's derivations applied.
func (f *fanout) derived() []slog.Handler {
	base := f.down.list()
	f.cache.mu.Lock()
	defer f.cache.mu.Unlock()
	// A concurrent call may have read a longer list and filled the cache past base already.
	for i := len(f.cache.hs); i < len(base); i++ {
		f.cache.hs = append(f.cache.hs, apply(base[i], f.ds))
	}
	return f.cache.hs[:len(f.cache.hs):len(f.cache.hs)]
}

// Enabled reports whether next or any downstream handler handles records at level.
func (f *fanout) Enabled(ctx context.Context, level slog.Level) bool {
	if f.target().Enabled(ctx, level) {
		return true
	}
	return slices.ContainsFunc(f.derived(), func(h slog.Handler) bool { return h.Enabled(ctx, level) })
}

// Handle hands a copy of rec to next and to each downstream handler enabled for its level, and
// returns their errors joined.
func (f *fanout) Handle(ctx context.Context, rec slog.Record) error {
	var errs []error
	for _, h := range append([]slog.Handler{f.target()}, f.derived()...) {
		if h.Enabled(ctx, rec.Level) {
			errs = append(errs, h.Handle(ctx, rec.Clone()))
		}
	}
	return errors.Join(errs...)
}

// WithAttrs returns a fanout whose handlers carry attrs. With no attrs it returns f.
func (f *fanout) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return f
	}
	return f.derive(derivation{attrs: slices.Clone(attrs)})
}

// WithGroup returns a fanout whose handlers open the group name. An empty name returns f.
func (f *fanout) WithGroup(name string) slog.Handler {
	if name == "" {
		return f
	}
	return f.derive(derivation{group: name})
}

// derive returns a fanout with d applied to next and recorded for the downstream handlers.
func (f *fanout) derive(d derivation) *fanout {
	g := newFanout(f.next, f.down)
	if g.next != nil {
		g.next = apply(g.next, []derivation{d})
	}
	g.ds = append(slices.Clip(f.ds), d)
	return g
}
