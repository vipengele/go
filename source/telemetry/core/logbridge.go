package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
)

// loggerName is the instrumentation scope of the log records NewLogHandler exports.
const loggerName = "go.vipengele.org/telemetry/core"

// groupValueKey is the key under which a scalar attribute sits inside the group sharing its key.
const groupValueKey = "_value"

// logHandler exports slog records to an OpenTelemetry logger.
type logHandler struct {
	logger log.Logger

	// levels holds the attributes WithAttrs added at each open group: levels[0] is the top level, and
	// each later level is a group WithGroup opened inside the one before it. It is never empty.
	levels []logLevel

	// bound is what a record with no attributes of its own carries: every level's attributes, wrapped
	// in their groups.
	bound []attribute.KeyValue
}

// logLevel is one open group of a logHandler and the attributes added inside it.
type logLevel struct {
	name  string
	attrs []attribute.KeyValue
}

// NewLogHandler returns an slog.Handler that exports each record to the logger provider of t as an
// OpenTelemetry log record: the record's time, its level as the severity, its message as the body
// and its attributes as attributes. A group is exported as a map attribute named after the group, so a
// group "request" holding "id" is the attribute "request" with the entry "id", and stays apart from
// a literal attribute keyed "request.id". An inline group (empty name) adds its attributes to the
// enclosing level, and a group with no attributes adds nothing. The trace and span IDs come from the context passed to Handle, so a record
// logged inside a span carries that span's IDs.
//
// Attributes sharing a key at one level are joined into one, since the log record keeps one value per
// key. Two groups become one map holding the attributes of both, joined the same way at every depth.
// A scalar and a group become the group's map with the scalar under the key "_value", so
// With("request", "incoming").WithGroup("request") exports "request" holding "_value" and the
// group's attributes. Two scalars, or a scalar and a "_value" in the group, keep the later one.
//
// Each named group, from WithGroup or slog.Group, nests one map deeper. The log SDK's default
// attribute value depth limit is 64: the outermost map is depth 1, so the attributes of up to 64
// nested groups are exported, and a map nested deeper is exported empty.
//
// The handler redacts nothing: it is the downstream handler of a redacting logger, which removes
// secrets before a record reaches it. A disabled or nil t gives a handler whose Enabled reports
// false, so slog skips the record before building it.
func NewLogHandler(t *Telemetry) slog.Handler {
	return &logHandler{
		logger: t.LoggerProvider().Logger(loggerName),
		levels: []logLevel{{}},
	}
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

	if r.NumAttrs() == 0 {
		rec.AddAttributes(h.bound...)
	} else {
		kvs := slices.Clone(h.levels[len(h.levels)-1].attrs)

		r.Attrs(func(a slog.Attr) bool {
			kvs = appendAttr(kvs, a)

			return true
		})

		rec.AddAttributes(h.wrap(mergeKeys(kvs))...)
	}

	h.logger.Emit(ctx, rec)

	return nil
}

// WithAttrs returns a handler that adds attrs to every record.
func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}

	c := *h
	c.levels = slices.Clone(h.levels)

	last := len(c.levels) - 1
	c.levels[last].attrs = slices.Clone(c.levels[last].attrs)

	for _, a := range attrs {
		c.levels[last].attrs = appendAttr(c.levels[last].attrs, a)
	}

	c.levels[last].attrs = mergeKeys(c.levels[last].attrs)
	c.bound = c.wrap(c.levels[last].attrs)

	return &c
}

// WithGroup returns a handler that nests the attributes it later receives in the map attribute name.
func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	// A group with no attributes adds nothing, so c keeps the bound attributes of h.
	c := *h
	c.levels = append(slices.Clone(h.levels), logLevel{name: name})

	return &c
}

// wrap nests kvs, the attributes of the innermost level, in each open group, innermost first, next
// to the attributes of the level that encloses it. An empty group adds nothing.
func (h *logHandler) wrap(kvs []attribute.KeyValue) []attribute.KeyValue {
	for i := len(h.levels) - 1; i > 0; i-- {
		outer := slices.Clone(h.levels[i-1].attrs)
		if len(kvs) > 0 {
			outer = mergeKeys(append(outer, attribute.Map(h.levels[i].name, kvs...)))
		}

		kvs = outer
	}

	return kvs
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

// appendAttr appends a to kvs. A group is a map attribute named after it, an inline group (empty
// key) splices its attributes into kvs, and an empty attribute or group adds nothing.
func appendAttr(kvs []attribute.KeyValue, a slog.Attr) []attribute.KeyValue {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return kvs
	}

	if a.Value.Kind() != slog.KindGroup {
		return append(kvs, attribute.KeyValue{Key: attribute.Key(a.Key), Value: value(a.Value)})
	}

	if a.Key == "" {
		for _, g := range a.Value.Group() {
			kvs = appendAttr(kvs, g)
		}

		return kvs
	}

	var children []attribute.KeyValue
	for _, g := range a.Value.Group() {
		children = appendAttr(children, g)
	}

	if len(children) == 0 {
		return kvs
	}

	return append(kvs, attribute.Map(a.Key, mergeKeys(children)...))
}

// mergeKeys returns kvs with the attributes sharing a key joined into one, at the position of the
// first, by the rule NewLogHandler documents. kvs is returned as it is when no key repeats.
func mergeKeys(kvs []attribute.KeyValue) []attribute.KeyValue {
	if !hasRepeatedKey(kvs) {
		return kvs
	}

	out := make([]attribute.KeyValue, 0, len(kvs))
	index := make(map[attribute.Key]int, len(kvs))

	for _, kv := range kvs {
		i, ok := index[kv.Key]
		if !ok {
			index[kv.Key] = len(out)
			out = append(out, kv)

			continue
		}

		if out[i].Value.Type() != attribute.MAP && kv.Value.Type() != attribute.MAP {
			out[i] = kv

			continue
		}

		out[i] = attribute.Map(string(kv.Key), mergeKeys(append(entries(out[i]), entries(kv)...))...)
	}

	return out
}

// smallKeySet is the length up to which hasRepeatedKey compares every pair, which allocates nothing
// and beats a map for a handful of attributes.
const smallKeySet = 8

// hasRepeatedKey reports whether two attributes of kvs share a key.
func hasRepeatedKey(kvs []attribute.KeyValue) bool {
	if len(kvs) > smallKeySet { // [lydite:exclude_from_mutation][the pairwise and the map paths answer alike at every length, and neither allocates up to smallKeySet; the threshold only picks the faster one]
		seen := make(map[attribute.Key]struct{}, len(kvs))

		for _, kv := range kvs {
			if _, ok := seen[kv.Key]; ok {
				return true
			}

			seen[kv.Key] = struct{}{}
		}

		return false
	}

	for i := range kvs {
		for j := range i {
			if kvs[i].Key == kvs[j].Key {
				return true
			}
		}
	}

	return false
}

// entries returns the entries of a map attribute, or a scalar attribute as the one entry
// groupValueKey. The slice is a copy.
func entries(kv attribute.KeyValue) []attribute.KeyValue {
	if kv.Value.Type() == attribute.MAP {
		return kv.Value.AsMap()
	}

	return []attribute.KeyValue{{Key: groupValueKey, Value: kv.Value}}
}

// value maps a resolved, non-group slog value to an attribute value. A duration is its nanoseconds,
// a time its RFC 3339 string, a uint64 above math.MaxInt64 its decimal string, an error its message,
// a byte slice itself, and any other value its %+v formatting.
func value(v slog.Value) attribute.Value {
	switch v.Kind() {
	case slog.KindBool:
		return attribute.BoolValue(v.Bool())
	case slog.KindDuration:
		return attribute.Int64Value(v.Duration().Nanoseconds())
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
			return attribute.StringValue(logErrorMessage(x))
		default:
			return attribute.StringValue(fmt.Sprintf("%+v", x))
		}
	}
}

// logErrorMessage uses the error's own message even when it implements fmt.Formatter.
// If Error panics, match the text and JSON handlers in log/slog.
func logErrorMessage(err error) (message string) {
	defer func() {
		if r := recover(); r != nil {
			if v := reflect.ValueOf(err); v.Kind() == reflect.Pointer && v.IsNil() {
				message = "<nil>"

				return
			}

			message = fmt.Sprintf("!PANIC: %v", r)
		}
	}()

	return err.Error()
}
