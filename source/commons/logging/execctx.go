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

// groupKey is the key of the group [execctx.Attrs] returns first, defined as groupKey in
// go.vipengele.org/commons/execctx, which refuses it as a property name.
const groupKey = "execution_context"

// idKey is the key of the member of the [groupKey] group holding the ID of the node.
const idKey = "id"

func newExecctxHandler(next slog.Handler) slog.Handler { return &execctxHandler{next: next} }

// Enabled reports whether next handles records at level.
func (h *execctxHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle hands next rec with the execution context attributes of ctx added, and rec as it is when
// ctx holds no node or rec already carries them. A record carries them when one of its top-level
// attributes keyed [groupKey] is a group whose "id" member is the ID of the node ctx holds. The
// check reads the record, not the context: an execctxHandler beneath another, such as the one of a
// Logger installed as the [slog] default under [Default], or of a Logger handed in as a downstream
// handler, receives the record the one above enriched and adds nothing, whatever an adapter
// between them changed in its time or level, while any record that does not carry them, such as a
// fresh one a downstream handler writes through another Logger with the same context, gets them.
// An attribute the caller passes with the key [groupKey] whose value is not a group, or is a group
// without that ID, stays in the record and the execution context attributes follow it. A Logger
// nested under one whose redaction has a key rule on [groupKey] receives the group rewritten into
// another kind of value and adds its own group again, so the record carries a duplicate marker
// rather than losing the execution context.
func (h *execctxHandler) Handle(ctx context.Context, rec slog.Record) error {
	if ctx == nil {
		return h.next.Handle(ctx, rec)
	}
	id := execctx.ID(ctx)
	if id == "" || hasExecctx(rec, id) {
		return h.next.Handle(ctx, rec)
	}
	rec = rec.Clone()
	rec.AddAttrs(execctx.Attrs(ctx)...)
	return h.next.Handle(ctx, rec)
}

// hasExecctx reports whether rec carries a top-level attribute keyed [groupKey] whose value is a
// group with an [idKey] member holding the string id.
func hasExecctx(rec slog.Record, id string) bool {
	found := false
	rec.Attrs(func(a slog.Attr) bool {
		if a.Key != groupKey {
			return true
		}
		v := a.Value.Resolve()
		if v.Kind() != slog.KindGroup {
			return true
		}
		for _, m := range v.Group() {
			if m.Key != idKey {
				continue
			}
			mv := m.Value.Resolve()
			if mv.Kind() == slog.KindString && mv.String() == id {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// WithAttrs returns a handler whose next carries attrs.
func (h *execctxHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &execctxHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup returns a handler whose next opens the group name.
func (h *execctxHandler) WithGroup(name string) slog.Handler {
	return &execctxHandler{next: h.next.WithGroup(name)}
}
