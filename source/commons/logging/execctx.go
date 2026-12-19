package logging

import (
	"context"
	"log/slog"

	"go.vipengele.org/commons/execctx"
)

// execctxHandler is the outermost handler of a [Logger]. It adds to each record the attributes
// [execctx.Attrs] returns for the context the record is written with, before the redacting handler
// beneath it sees the record, so they are redacted by the same rules as the record's own
// attributes and reach the Logger's handler and every downstream handler. A record written under a
// group carries them inside that group, as it carries its own attributes.
type execctxHandler struct{ next slog.Handler }

// execctxAdded is the context key that marks a context whose execution context attributes a
// handler has added to the record handed on with it. An execctxHandler beneath another, such as
// the one of a Logger installed as the [slog] default under [Default], or of a Logger handed in as
// a downstream handler, finds the mark and adds nothing, so a record carries the attributes once.
type execctxAdded struct{}

func newExecctxHandler(next slog.Handler) slog.Handler { return &execctxHandler{next: next} }

// Enabled reports whether next handles records at level.
func (h *execctxHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle hands next rec with the execution context attributes of ctx added, and rec as it is when
// ctx holds no node or a handler above has added them.
func (h *execctxHandler) Handle(ctx context.Context, rec slog.Record) error {
	if ctx == nil || ctx.Value(execctxAdded{}) != nil {
		return h.next.Handle(ctx, rec)
	}
	attrs := execctx.Attrs(ctx)
	if len(attrs) == 0 {
		return h.next.Handle(ctx, rec)
	}
	rec = rec.Clone()
	rec.AddAttrs(attrs...)
	return h.next.Handle(context.WithValue(ctx, execctxAdded{}, true), rec)
}

// WithAttrs returns a handler whose next carries attrs.
func (h *execctxHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &execctxHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup returns a handler whose next opens the group name.
func (h *execctxHandler) WithGroup(name string) slog.Handler {
	return &execctxHandler{next: h.next.WithGroup(name)}
}
