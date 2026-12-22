package logging

import (
	"encoding"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
)

// The path Rules of a redactor read a record as the JSON object [slog.JSONHandler] writes for it: a
// group is an object under its name, an inline group adds no key, and the message is the member
// "msg" of the root. [redaction.Redactor.PathMarker] judges each node by its key path, and
// [redaction.Redactor.JSONBytes] rewrites the value of a claimed node, alone in the objects that path
// names, so a logger and a JSON body are redacted by the same Rules in the same order.

// within returns the key path of the member name of the node at path. An empty name, that of an
// inline group, adds no key.
func within(path []string, name string) []string {
	if name == "" {
		return path
	}
	return append(slices.Clip(path), name)
}

// at returns raw, a JSON value, redacted as the node at path of a document. A Rule that claims a node
// above it puts its marker in place of raw too.
func (r *redactor) at(path []string, raw string) (string, error) {
	var doc strings.Builder
	for _, name := range path {
		key, _ := encodeJSON(name) // a string always encodes
		doc.WriteString("{" + key + ":")
	}
	doc.WriteString(raw)
	doc.WriteString(strings.Repeat("}", len(path)))
	clean, _, err := r.JSONBytes([]byte(doc.String()))
	for range path {
		var node map[string]json.RawMessage
		if json.Unmarshal(clean, &node) != nil {
			break // the marker of a claimed node above, or nothing beside an error
		}
		for _, member := range node {
			clean = member
		}
	}
	return string(clean), err
}

// claimed returns the marker of the Rule, by name or by path, that claims the node at path or one
// above it, and reports whether one does. A node that cannot be judged is claimed.
func (r *redactor) claimed(path []string) (string, bool) {
	return r.PathMarker(path)
}

// jsonString returns the string the JSON value raw is, and reports whether it is one.
func jsonString(raw string) (s string, ok bool) {
	ok = strings.HasPrefix(raw, `"`) && json.Unmarshal([]byte(raw), &s) == nil
	return s, ok
}

// claimedText returns what replaces v, a string or number at path, a node a Rule claims with the
// marker mk: mk itself when v does not encode, as an infinity does not, or cannot be judged.
func (r *redactor) claimedText(path []string, v any, mk string) string {
	raw, _ := encodeJSON(v)   // empty on an error, which no document holds
	out, _ := r.at(path, raw) // empty on an error, which is no JSON string
	if s, ok := jsonString(out); ok {
		return s
	}
	return mk
}

// message returns msg, the message of a record, redacted: as the Rule that claims the root member
// "msg" says, and by [redaction.Redactor.Text] when none does.
func (r *redactor) message(msg string) string {
	if r.HasPathRules() {
		path := []string{slog.MessageKey}
		if mk, ok := r.claimed(path); ok {
			return r.claimedText(path, msg, mk)
		}
	}
	return r.Text(msg)
}

// pathAttr returns a, its value resolved, in the groups path names, redacted for a handler of format,
// and reports whether it is done: when a Rule claims a, when its value is of kind [slog.KindAny], and
// when a is the zero attribute, which a handler ignores. [redactor.attr] redacts any other.
//
// A claimed string or number takes the Rule's Strategy, and a claimed group, boolean, time or
// duration its marker whole.
func (r *redactor) pathAttr(path []string, a slog.Attr, format Format) (slog.Attr, bool) {
	kind := a.Value.Kind()
	if a.Equal(slog.Attr{}) {
		return a, true
	}
	if a.Key == "" && kind == slog.KindGroup {
		return a, false
	}
	path = append(slices.Clip(path), a.Key)
	mk, claimed := r.claimed(path)
	if !claimed && kind != slog.KindAny {
		return a, false
	}
	a.Key = r.Name(a.Key)
	switch kind {
	case slog.KindAny:
		a.Value = r.pathAny(path, a.Value.Any(), mk, claimed, format)
	case slog.KindString, slog.KindInt64, slog.KindUint64, slog.KindFloat64:
		a.Value = slog.StringValue(r.claimedText(path, a.Value.Any(), mk))
	default:
		a.Value = slog.StringValue(mk)
	}
	return a, true
}

// pathAny returns v, the node at path, redacted as the JSON value a [json.Encoder] writes for it, a
// string when that value is one and a [json.RawMessage] otherwise, in both formats: the %+v form of
// a struct or a map has no keys a path can name. A value [leafText] reads is redacted as its text.
// claimed is set when a Rule claims the node, with the marker mk.
//
// For [FormatText], the JSON form of a value [writesText] reports is never written, as it holds what
// an Error, String or Format method leaves out. A claimed one becomes mk. Any other is encoded only to be
// judged: one the path Rules and the checks of its JSON form leave as it is, and that holds nothing
// [hidesFromJSON] reports, takes the form [redactor.textAny] writes. Any other becomes a marker, as
// its text has no keys and prints what no check of the JSON form reads.
//
// Bytes the encoder writes in base64 or as decimal values are checked as [redactor.jsonAny] checks
// them; a claimed value holding a secret in such bytes becomes mk, as the runes a mask or partial
// Strategy keeps would encode part of it. A value that does not encode, or that the redactor cannot
// judge, becomes a marker: a path Rule may name something in it.
func (r *redactor) pathAny(path []string, v any, mk string, claimed bool, format Format) slog.Value {
	if !claimed {
		mk = untagged
	}
	if text := leafText(v, format); text != nil {
		s, err := render(text)
		switch {
		case err != nil:
			return slog.StringValue(mk)
		case claimed:
			return slog.StringValue(r.claimedText(path, s, mk))
		}
		return slog.StringValue(r.Text(s))
	}
	own := format == FormatText && writesText(v)
	if own && claimed {
		return slog.StringValue(mk)
	}
	raw, err := render(func() (string, error) { return encodeJSON(v) })
	if err != nil {
		return slog.StringValue(mk)
	}
	decoded := raw
	for _, sub := range r.jsonBytes(v) {
		decoded = replaceOutsideStrings(decoded, sub.form, sub.clean)
	}
	decoded = r.DecodeBytes(decoded)
	if claimed && decoded != raw {
		return slog.StringValue(mk)
	}
	out, err := r.at(path, decoded)
	if err != nil {
		return slog.StringValue(mk)
	}
	if own {
		if out != raw || hidesFromJSON(reflect.ValueOf(v)) {
			return slog.StringValue(mk)
		}
		return r.textAny(slog.AnyValue(v))
	}
	s, ok := jsonString(out)
	switch {
	case !ok:
		return slog.AnyValue(json.RawMessage(out))
	case claimed:
		return slog.StringValue(s)
	}
	return slog.StringValue(r.Text(s))
}

// leafText returns a function that renders v, a value written as text that holds no keys, and nil
// otherwise. For [FormatJSON] that is an error that is not a [json.Marshaler], as its error text.
// For [FormatText] it is an error, as its error text; the text of a [encoding.TextAppender] or a
// [encoding.TextMarshaler]; and a byte slice and the %+v form of nil, a boolean, a number and a
// string, which is the String of a [fmt.Stringer], unless v is a [json.Marshaler] that is neither a
// [fmt.Stringer] nor a [fmt.Formatter].
func leafText(v any, format Format) func() (string, error) {
	_, marshaler := v.(json.Marshaler)
	if err, ok := v.(error); ok && (format == FormatText || !marshaler) {
		return func() (string, error) { return err.Error(), nil }
	}
	if format == FormatJSON {
		return nil
	}
	switch t := v.(type) {
	case json.RawMessage, *json.RawMessage:
		return nil // its String is its JSON text, which has keys
	case encoding.TextAppender:
		return func() (string, error) {
			b, err := t.AppendText(nil)
			return string(b), err
		}
	case encoding.TextMarshaler:
		return func() (string, error) {
			b, err := t.MarshalText()
			return string(b), err
		}
	case fmt.Stringer, fmt.Formatter:
	case json.Marshaler:
		return nil
	}
	if b, ok := byteSlice(v); ok {
		return func() (string, error) { return string(b), nil }
	}
	if k := reflect.ValueOf(v).Kind(); k <= reflect.Float64 || k == reflect.String {
		return func() (string, error) { return fmt.Sprintf("%+v", v), nil }
	}
	return nil
}
