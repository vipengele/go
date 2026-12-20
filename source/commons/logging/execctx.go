package logging

import (
	"context"
	"log/slog"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/securityctx"
)

// execctxHandler is the outermost handler of a [Logger]. It adds to each record the attributes
// [execctx.Attrs] and [securityctx.Attrs] return for the context the record is written with, in that
// order, before the redacting handler
// beneath it sees the record, so they are redacted by the same rules as the record's own
// attributes and reach the Logger's handler and every downstream handler. A record written under a
// group carries them inside that group, as it carries its own attributes.
type execctxHandler struct{ next slog.Handler }

func newExecctxHandler(next slog.Handler) slog.Handler { return &execctxHandler{next: next} }

// unwrapExecctx returns the handler beneath h when h is the execctxHandler of a [Logger], and h
// otherwise. A Logger's handler entering another Logger's chain, as a downstream handler, as the
// handler Wrap writes through or as the [slog] default, is unwrapped, so a record passing through
// both is enriched once, by the outer Logger, and redacted by the rules of both.
func unwrapExecctx(h slog.Handler) slog.Handler {
	if e, ok := h.(*execctxHandler); ok {
		return e.next
	}
	return h
}

// Enabled reports whether next handles records at level.
func (h *execctxHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle hands next rec with the execution context attributes of ctx added when ctx holds a node,
// then the security context attributes when ctx holds a security context, and rec as it is when
// ctx is nil or holds neither. Each is added on its own condition, so a security context reaches
// the record whatever execution context ctx holds. It enriches every record it is handed, whatever
// the record carries: a record passing through another Logger, as a downstream handler, as the
// [slog] default under [Default] or as the handler [Wrap] writes through, is enriched once, because
// that Logger's handler is entered beneath its execctxHandler. A handler of the caller's own that hands a record
// it received to [Logger.Handler] has the attributes added again, unredacted by the rules of the
// Logger that enriched it first, so such a handler must not forward an enriched record there.
//
// A caller attribute keyed "execution_context", or named like a property, whether an attribute of
// rec, bound with With or inside an inline group, is redacted by the rules for its own key and
// written beside the execution context's attributes as [slog] writes any repeated key. The
// execution context's attributes are added after every attribute of rec and every bound attribute
// at their level, so a reader that keeps the last of repeated keys reads them. The same holds for a
// caller attribute keyed "security_context" and the security context's group.
func (h *execctxHandler) Handle(ctx context.Context, rec slog.Record) error {
	if ctx == nil {
		return h.next.Handle(ctx, rec)
	}
	var attrs []slog.Attr
	if execctx.ID(ctx) != "" {
		attrs = execctx.Attrs(ctx)
	}
	attrs = append(attrs, securityctx.Attrs(ctx)...)
	if len(attrs) == 0 {
		return h.next.Handle(ctx, rec)
	}
	rec = rec.Clone()
	rec.AddAttrs(attrs...)
	return h.next.Handle(ctx, rec)
}

// WithAttrs returns a handler whose next carries attrs.
func (h *execctxHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &execctxHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup returns a handler whose next opens the group name.
func (h *execctxHandler) WithGroup(name string) slog.Handler {
	return &execctxHandler{next: h.next.WithGroup(name)}
}
