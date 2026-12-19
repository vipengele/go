package logging

import (
	"context"
	"log/slog"
	"time"

	"go.vipengele.org/commons/execctx"
)

// execctxHandler is the outermost handler of a [Logger]. It adds to each record the attributes
// [execctx.Attrs] returns for the context the record is written with, before the redacting handler
// beneath it sees the record, so they are redacted by the same rules as the record's own
// attributes and reach the Logger's handler and every downstream handler. A record written under a
// group carries them inside that group, as it carries its own attributes.
type execctxHandler struct{ next slog.Handler }

// execctxAdded is the context key under which a handler records the identity of the record it
// handed on with the execution context attributes added. An execctxHandler beneath another, such as
// the one of a Logger installed as the [slog] default under [Default], or of a Logger handed in as
// a downstream handler, adds nothing to that same record, so it carries the attributes once. Any
// other record written with the context, such as a fresh one a downstream handler writes through
// another Logger, has another identity and gets the attributes.
type execctxAdded struct{}

// recordID identifies a record as it passes through the handlers of a Logger. The message is left
// out because the redacting handler rewrites it; a fresh record differs in its time and its PC.
type recordID struct {
	time  time.Time
	level slog.Level
	pc    uintptr
}

func idOf(rec slog.Record) recordID { return recordID{time: rec.Time, level: rec.Level, pc: rec.PC} }

// is reports whether rec is the record id identifies.
func (id recordID) is(rec slog.Record) bool {
	return id.time.Equal(rec.Time) && id.level == rec.Level && id.pc == rec.PC
}

func newExecctxHandler(next slog.Handler) slog.Handler { return &execctxHandler{next: next} }

// Enabled reports whether next handles records at level.
func (h *execctxHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle hands next rec with the execution context attributes of ctx added, and rec as it is when
// ctx holds no node or a handler above has added them to this record.
func (h *execctxHandler) Handle(ctx context.Context, rec slog.Record) error {
	if ctx == nil {
		return h.next.Handle(ctx, rec)
	}
	if id, ok := ctx.Value(execctxAdded{}).(recordID); ok && id.is(rec) {
		return h.next.Handle(ctx, rec)
	}
	attrs := execctx.Attrs(ctx)
	if len(attrs) == 0 {
		return h.next.Handle(ctx, rec)
	}
	rec = rec.Clone()
	rec.AddAttrs(attrs...)
	return h.next.Handle(context.WithValue(ctx, execctxAdded{}, idOf(rec)), rec)
}

// WithAttrs returns a handler whose next carries attrs.
func (h *execctxHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &execctxHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup returns a handler whose next opens the group name.
func (h *execctxHandler) WithGroup(name string) slog.Handler {
	return &execctxHandler{next: h.next.WithGroup(name)}
}
