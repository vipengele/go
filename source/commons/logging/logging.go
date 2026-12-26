package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"slices"
	"time"

	"go.vipengele.org/commons/redaction"
)

// Format is the form a [Logger]'s handler writes records in. The zero value is [FormatText].
type Format int

const (
	// FormatText is the [slog.TextHandler] form.
	FormatText Format = iota
	// FormatJSON is the [slog.JSONHandler] form.
	FormatJSON
)

// String returns the name of f, "text" or "json"; any other value is "unknown".
func (f Format) String() string {
	switch f {
	case FormatText:
		return "text"
	case FormatJSON:
		return "json"
	default:
		return "unknown"
	}
}

// Options configures [New].
type Options struct {
	// Level is the minimum level a record needs to be written to Writer. A downstream handler
	// decides its own level.
	Level slog.Level
	// Format selects the text or JSON handler. The zero value is [FormatText].
	Format Format
	// Writer receives the records. A nil Writer means [os.Stderr].
	Writer io.Writer
	// Redaction names what is redacted. The zero value redacts nothing.
	Redaction redaction.Redaction
	// Downstream are handlers each record is handed to as well, once redacted. A path Rule is matched
	// from the Logger's root and does not see groups a handler already has open.
	Downstream []slog.Handler
}

// HandlerOptions configures [Wrap].
type HandlerOptions struct {
	// Format is the format the wrapped handler writes, which decides the form a value of kind
	// [slog.KindAny] is rendered and redacted in. Any value other than [FormatJSON] is read as
	// [FormatText]. When Redaction holds a path Rule, a struct, a map or a slice is rendered as JSON
	// in both formats, as its %+v form has no keys a path can name; an error, and in [FormatText] an
	// [encoding.TextAppender], an [encoding.TextMarshaler] or a byte slice, keeps its own text. In
	// [FormatText], a value that is, or holds, a string or composite error, [fmt.Stringer] or
	// [fmt.Formatter] keeps its %+v form, and is replaced by a marker when a path Rule claims it or
	// names something in its JSON form, or when it holds something that form leaves out, such as an
	// unexported field or one tagged `json:"-"`.
	Format Format
	// Redaction names what is redacted. The zero value redacts nothing.
	Redaction redaction.Redaction
	// Downstream are handlers each record is handed to as well, once redacted. A path Rule is matched
	// from the Logger's root and does not see groups a handler already has open.
	Downstream []slog.Handler
}

// Logger is a [slog] logger that redacts every record before any handler sees it. It keeps its
// [slog.Logger] to itself, so nothing that holds a Logger can write a record unredacted. The zero
// Logger is not usable; build one with [New], [Wrap], [Default] or [Discard]. A Logger is safe for
// concurrent use.
type Logger struct {
	logger *slog.Logger
	// writer is the redacting writer beneath the handler, nil for a Logger built around a handler.
	writer *redaction.Writer
	down   *downstreams
}

// New builds a Logger that writes to opts.Writer in opts.Format, with both layers of redaction
// built from one redactor: the handler redacts each record's message and attributes, and the
// writer redacts each line on its way to opts.Writer, read by its shape whatever opts.Format. New
// returns an error when opts.Format is not [FormatText] or [FormatJSON].
func New(opts Options) (*Logger, error) {
	if opts.Format != FormatText && opts.Format != FormatJSON {
		return nil, fmt.Errorf("unsupported log format %q", opts.Format.String())
	}

	dst := opts.Writer
	if dst == nil {
		dst = os.Stderr
	}
	r := newRedactor(opts.Redaction)
	w := redaction.NewWriter(dst, r.Redactor)
	handlerOpts := &slog.HandlerOptions{Level: opts.Level}
	var h slog.Handler
	if opts.Format == FormatJSON {
		h = slog.NewJSONHandler(w, handlerOpts)
	} else {
		h = slog.NewTextHandler(w, handlerOpts)
	}
	l := build(h, r, opts.Format, opts.Downstream)
	l.writer = w
	return l, nil
}

// Wrap builds a Logger that writes through h. It has the handler layer of redaction only: h
// receives each record redacted, but bytes h writes on its own are not, as the writer beneath an
// arbitrary handler is not known. [Logger.Writer] of the Logger is nil. A path Rule is matched from
// the Logger's root and does not see groups h already has open.
func Wrap(h slog.Handler, opts HandlerOptions) *Logger {
	return build(h, newRedactor(opts.Redaction), opts.Format, opts.Downstream)
}

// Default returns a Logger that writes through the handler of [slog.Default] as it is when each
// record is written, with the zero [redaction.Redaction], which redacts nothing: a library given no logger
// writes its records as they are, unless the [slog] default redacts, as the handler of a Logger
// built with a [redaction.Redaction] does. A value of kind [slog.KindAny], in a
// record or given to [Logger.With], is rendered when the record is written, in the form that
// handler writes: the format of a handler of a Logger of this package, [FormatJSON] for a
// [slog.JSONHandler] and [FormatText] for any other handler, so a slice, a map or a struct reaches
// a JSON default as JSON. Each call returns a Logger with no downstream handler, and its
// [Logger.Writer] is nil. A [slog] default that writes through this Logger's handler recurses
// without end; [Logger.FollowsDefault] tells whether a Logger is one that would.
func Default() *Logger {
	return build(nil, newRedactor(redaction.NewRedaction()), FormatText, nil)
}

// Discard returns a Logger that writes nothing, with the zero [redaction.Redaction], which redacts nothing.
// A downstream handler added to it still receives each record. Its [Logger.Writer] is nil.
func Discard() *Logger {
	return Wrap(slog.DiscardHandler, HandlerOptions{})
}

// build returns a Logger whose redacting handler redacts with r and writes through next in
// format, or through the [slog] default in its own format when next is nil, and through every
// handler of downstream. Above the redacting handler sits the handler that adds the execution
// context and security context attributes of each record's context, so they are redacted with the
// record. A next that
// is the handler of another Logger is entered beneath its enrichment.
func build(next slog.Handler, r *redactor, format Format, downstream []slog.Handler) *Logger {
	down := &downstreams{}
	for _, h := range downstream {
		down.add(h)
	}
	if next != nil {
		next = unwrapExecctx(next)
	}
	h := newRedactingHandler(newFanout(next, down), r, format)
	if next == nil {
		h = newFollowingHandler(newFanout(nil, down), r)
	}
	return &Logger{logger: slog.New(newExecctxHandler(h)), down: down}
}

// Handler returns the handler of l, which adds the execution context and security context
// attributes of each record's context and redacts. A [slog.Logger] built over it does both as l does.
func (l *Logger) Handler() slog.Handler { return l.logger.Handler() }

// Writer returns the redacting writer beneath the handler of a Logger built by [New], and nil for
// any other Logger. It holds the bytes after the last newline until a later write completes the
// line or until [redaction.Writer.Flush]. Every record goes through it, so a record, a Flush or a
// Close can end a line that another writer has not finished, and the rest of a secret in that line
// is then written in clear. For raw or subprocess output, take one [Logger.RedactingWriter] for each
// stream and close it when the stream ends.
func (l *Logger) Writer() *redaction.Writer { return l.writer }

// RedactingWriter returns a writer over dst that redacts each line as l redacts records, for output
// that must not pass through the handler of l. A Logger that [Wrap] built over the handler of another
// Logger has the rules of both applied, its own first. It does not see the rules of the [slog]
// default, of a handler of another package or of downstream handlers, and with no rules it writes
// each line as given. It holds the bytes after the last newline until a later write completes the
// line. [redaction.Writer.Flush] writes them, except when the rules of more than one Logger apply:
// they are then held until the line is complete.
func (l *Logger) RedactingWriter(dst io.Writer) *redaction.Writer {
	var rs []*redaction.Redactor
	h := l.logger.Handler()
	for {
		r, ok := unwrapExecctx(h).(*redactingHandler)
		if !ok {
			break
		}
		if r.r.HasRules() {
			rs = append(rs, r.r.Redactor)
		}
		// The redacting handler of a Logger always writes through a fanout.
		h = r.next.(*fanout).next
	}
	if len(rs) == 0 {
		return redaction.NewWriter(dst, redaction.New(redaction.NewRedaction()))
	}
	for _, r := range slices.Backward(rs[1:]) {
		dst = redaction.NewWriter(dst, r)
	}
	return redaction.NewWriter(dst, rs[0])
}

// AddDownstream hands every record l and every Logger derived from the same built Logger write
// from now on to h as well, once redacted, with the attributes and groups of the Logger that
// writes it. It is safe to call while records are written. Once the handler of l is that of the
// [slog] default, no handler that writes through the log package may be added, such as slog's initial
// handler, one built over it, or one that writes to log.Writer(): the log package may then write to
// l, so the next record deadlocks.
func (l *Logger) AddDownstream(h slog.Handler) { l.down.add(h) }

// HasDownstream reports whether l has a downstream handler, whether given when it was built or added
// by [Logger.AddDownstream] to it or to a Logger derived from the same built Logger.
func (l *Logger) HasDownstream() bool { return len(l.down.list()) > 0 }

// FollowsDefault reports whether l writes through the [slog] default: through the handler of
// [slog.Default] as it is when each record is written, as a Logger of [Default] does, or one derived
// from it with [Logger.With] or [Logger.WithGroup], or one [Wrap] built over the handler of such a
// Logger; or through slog's initial handler, as one [Wrap] built over the handler of [slog.Default]
// before any [slog.SetDefault] does. Making the handler of such a Logger that of the [slog] default
// recurses without end or deadlocks, as slog's initial handler writes through the log package, which
// [slog.SetDefault] redirects to the new default. It does not see through a handler of another
// package, nor into downstream handlers.
func (l *Logger) FollowsDefault() bool {
	h := l.logger.Handler()
	for {
		r, ok := unwrapExecctx(h).(*redactingHandler)
		if !ok {
			// slog does not export the type of its initial handler, so only its name tells it.
			return fmt.Sprintf("%T", h) == "*slog.defaultHandler"
		}
		if r.follow {
			return true
		}
		h = r.next.(*fanout).next
	}
}

// With returns a Logger that adds args, redacted, to every record, as [slog.Logger.With] does.
func (l *Logger) With(args ...any) *Logger {
	return &Logger{logger: l.logger.With(args...), writer: l.writer, down: l.down}
}

// WithGroup returns a Logger that opens the group name, as [slog.Logger.WithGroup] does.
func (l *Logger) WithGroup(name string) *Logger {
	return &Logger{logger: l.logger.WithGroup(name), writer: l.writer, down: l.down}
}

// Enabled reports whether l writes records at level to its handler or to any downstream handler.
func (l *Logger) Enabled(ctx context.Context, level slog.Level) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	return l.logger.Handler().Enabled(ctx, level)
}

// Log writes a record at level, as [slog.Logger.Log] does.
func (l *Logger) Log(ctx context.Context, level slog.Level, msg string, args ...any) {
	l.log(ctx, level, msg, args...)
}

// LogAttrs writes a record at level, as [slog.Logger.LogAttrs] does.
func (l *Logger) LogAttrs(ctx context.Context, level slog.Level, msg string, attrs ...slog.Attr) {
	l.logAttrs(ctx, level, msg, attrs...)
}

// DebugContext writes a record at [slog.LevelDebug] with ctx.
func (l *Logger) DebugContext(ctx context.Context, msg string, args ...any) {
	l.log(ctx, slog.LevelDebug, msg, args...)
}

// InfoContext writes a record at [slog.LevelInfo] with ctx.
func (l *Logger) InfoContext(ctx context.Context, msg string, args ...any) {
	l.log(ctx, slog.LevelInfo, msg, args...)
}

// WarnContext writes a record at [slog.LevelWarn] with ctx.
func (l *Logger) WarnContext(ctx context.Context, msg string, args ...any) {
	l.log(ctx, slog.LevelWarn, msg, args...)
}

// ErrorContext writes a record at [slog.LevelError] with ctx.
func (l *Logger) ErrorContext(ctx context.Context, msg string, args ...any) {
	l.log(ctx, slog.LevelError, msg, args...)
}

// callerSkip is the number of frames between [runtime.Callers] and the caller of an exported
// method of [Logger]: Callers itself, log or logAttrs, and the exported method. Each exported
// method calls log or logAttrs directly, so a record's source is the line that logged it.
const callerSkip = 3

// log writes a record of args at level to l's handler when it is enabled.
func (l *Logger) log(ctx context.Context, level slog.Level, msg string, args ...any) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !l.Enabled(ctx, level) {
		return
	}
	var pcs [1]uintptr
	runtime.Callers(callerSkip, pcs[:])
	rec := slog.NewRecord(time.Now(), level, msg, pcs[0])
	rec.Add(args...)
	_ = l.logger.Handler().Handle(ctx, rec)
}

// logAttrs is log for attributes.
func (l *Logger) logAttrs(ctx context.Context, level slog.Level, msg string, attrs ...slog.Attr) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !l.Enabled(ctx, level) {
		return
	}
	var pcs [1]uintptr
	runtime.Callers(callerSkip, pcs[:])
	rec := slog.NewRecord(time.Now(), level, msg, pcs[0])
	rec.AddAttrs(attrs...)
	_ = l.logger.Handler().Handle(ctx, rec)
}
