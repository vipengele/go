package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
)

// loggerName is the instrumentation scope of the log records NewLogHandler exports.
const loggerName = "go.vipengele.org/telemetry/core"

// logHandler exports slog records to an OpenTelemetry logger.
type logHandler struct {
	logger log.Logger

	// attrs holds the attributes WithAttrs added, keyed with the groups open when it was called.
	attrs []attribute.KeyValue

	// prefix is the dotted path of the open groups, with a trailing dot, or empty.
	prefix string
}

// NewLogHandler returns an slog.Handler that exports each record to the logger provider of t as an
// OpenTelemetry log record: the record's time, its level as the severity, its message as the body
// and its attributes as attributes. A group's attributes are keyed with the group's name and a dot,
// as in "request.id". The trace and span IDs come from the context passed to Handle, so a record
// logged inside a span carries that span's IDs.
//
// The handler redacts nothing: it is the downstream handler of a redacting logger, which removes
// secrets before a record reaches it. A disabled or nil t gives a handler whose Enabled reports
// false, so slog skips the record before building it.
func NewLogHandler(t *Telemetry) slog.Handler {
	return &logHandler{logger: t.LoggerProvider().Logger(loggerName)}
}

// Enabled reports whether the logger exports records of level.
func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.logger.Enabled(ctx, log.EnabledParameters{Severity: severity(level)})
}

// Handle emits r as a log record.
func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	var rec log.Record

	rec.SetTimestamp(r.Time)
	rec.SetSeverity(severity(r.Level))
	rec.SetSeverityText(r.Level.String())
	rec.SetBody(attribute.StringValue(r.Message))
	rec.AddAttributes(h.attrs...)

	r.Attrs(func(a slog.Attr) bool {
		rec.AddAttributes(appendAttr(nil, h.prefix, a)...)

		return true
	})

	h.logger.Emit(ctx, rec)

	return nil
}

// WithAttrs returns a handler that adds attrs to every record.
func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}

	c := *h
	c.attrs = append([]attribute.KeyValue(nil), h.attrs...)

	for _, a := range attrs {
		c.attrs = appendAttr(c.attrs, h.prefix, a)
	}

	return &c
}

// WithGroup returns a handler that keys the attributes it later receives with name.
func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	c := *h
	c.prefix = h.prefix + name + "."

	return &c
}

// severity maps an slog level to the nearest OpenTelemetry severity at or below it.
func severity(l slog.Level) log.Severity {
	switch {
	case l >= slog.LevelError:
		return log.SeverityError
	case l >= slog.LevelWarn:
		return log.SeverityWarn
	case l >= slog.LevelInfo:
		return log.SeverityInfo
	case l >= slog.LevelDebug:
		return log.SeverityDebug
	default:
		return log.SeverityTrace
	}
}

// appendAttr appends a to kvs under prefix. A group is flattened into dotted keys, an inline group
// (empty key) adds no key segment, and an empty attribute or group adds nothing.
func appendAttr(kvs []attribute.KeyValue, prefix string, a slog.Attr) []attribute.KeyValue {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return kvs
	}

	if a.Value.Kind() == slog.KindGroup {
		if a.Key != "" {
			prefix += a.Key + "."
		}

		for _, g := range a.Value.Group() {
			kvs = appendAttr(kvs, prefix, g)
		}

		return kvs
	}

	return append(kvs, attribute.KeyValue{Key: attribute.Key(prefix + a.Key), Value: value(a.Value)})
}

// value maps a resolved, non-group slog value to an attribute value. A duration is its nanoseconds,
// a time its RFC 3339 string, a uint64 above math.MaxInt64 its decimal string, an error its message,
// a byte slice itself, and any other value its %+v formatting.
func value(v slog.Value) attribute.Value {
	switch v.Kind() {
	case slog.KindBool:
		return attribute.BoolValue(v.Bool())
	case slog.KindDuration:
		return attribute.Int64Value(int64(v.Duration() / time.Nanosecond))
	case slog.KindFloat64:
		return attribute.Float64Value(v.Float64())
	case slog.KindInt64:
		return attribute.Int64Value(v.Int64())
	case slog.KindString:
		return attribute.StringValue(v.String())
	case slog.KindTime:
		return attribute.StringValue(v.Time().Format(time.RFC3339Nano))
	case slog.KindUint64:
		if u := v.Uint64(); u <= math.MaxInt64 {
			return attribute.Int64Value(int64(u))
		}

		return attribute.StringValue(v.String())
	default:
		switch x := v.Any().(type) {
		case []byte:
			return attribute.ByteSliceValue(x)
		case error:
			return attribute.StringValue(x.Error())
		default:
			return attribute.StringValue(fmt.Sprintf("%+v", x))
		}
	}
}
