package logging

import (
	"bytes"
	"context"
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.vipengele.org/commons/redaction"
)

// untagged is the marker of what no single Rule names: a group whose name, no key of the redactor,
// the redactor rewrites, and a value a redactor holding path Rules cannot judge.
const untagged = "[REDACTED]"

// redactor redacts [slog] attributes with the rules of a [redaction.Redactor]. It is immutable
// and safe for concurrent use.
type redactor struct{ *redaction.Redactor }

// newRedactor returns a redactor for the rules of red.
func newRedactor(red redaction.Redaction) *redactor { return &redactor{redaction.New(red)} }

// attr returns a with its value resolved and every secret in it replaced, at any group depth,
// for a handler of format. path holds the names, as written, of the groups a sits in, the key path
// the path Rules read it by. The whole value of an attribute whose key is a key of the redactor
// is replaced as that key's Strategy says, by [redactor.keyValue]. A value of kind [slog.KindAny] is redacted by [redactor.anyValue].
// The key itself is redacted by [redaction.Redactor.Name], after the key's Strategy is looked up
// by the key as written, so a secret in an attribute name takes its Rule's marker, as it does in a
// property name inside a JSON value.
// With path Rules, [redactor.pathAttr] redacts what a Rule claims at the key path of a, and every
// value of kind [slog.KindAny].
// A redactor with no rule returns a with its value resolved, at any group depth, and otherwise as it
// is, so a value of kind [slog.KindAny], an error included, keeps its type.
// A value of [Content] or [Headers] is redacted by [redactor.exchangeAttr].
// An error is first replaced by what [redactor.withoutURLCredentials] returns for it, so every other rule
// and the rendering for format read the replacement.
func (r *redactor) attr(path []string, a slog.Attr, format Format) slog.Attr {
	if a.Value.Kind() == slog.KindLogValuer {
		if g, ok := a.Value.Any().(asGiven); ok {
			return r.exchangeAttr(path, a, g.exchange, format)
		}
	}
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindAny {
		switch v := a.Value.Any().(type) {
		case exchange:
			return r.exchangeAttr(path, a, v, format)
		case error:
			a.Value = slog.AnyValue(r.withoutURLCredentials(v))
		}
	}
	if r.HasPathRules() {
		if out, ok := r.pathAttr(path, a, format); ok {
			return out
		}
	} else if !r.HasRules() {
		if a.Value.Kind() == slog.KindGroup {
			a.Value = slog.GroupValue(r.attrs(path, a.Value.Group(), format)...)
		}
		return a
	}
	key := a.Key
	a.Key = r.Name(key)
	if mk, ok := r.KeyMarker(key); ok {
		a.Value = r.keyValue(key, a.Value, mk, format)
		return a
	}
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(r.Text(a.Value.String()))
	case slog.KindGroup:
		// A group whose name the redactor rewrites is replaced whole, as [redactor.groupMarker]
		// scopes a WithGroup of that name: a handler beneath this one sees only the rewritten name
		// and cannot apply a key Rule of its own to the members.
		if a.Key != key && len(a.Value.Group()) > 0 {
			a.Value = slog.StringValue(untagged)
			return a
		}
		a.Value = slog.GroupValue(r.attrs(within(path, key), a.Value.Group(), format)...)
	case slog.KindAny:
		a.Value = r.anyValue(a.Value, format)
	case slog.KindInt64:
		a.Value = r.number(a.Value, strconv.FormatInt(a.Value.Int64(), 10))
	case slog.KindUint64:
		a.Value = r.number(a.Value, strconv.FormatUint(a.Value.Uint64(), 10))
	case slog.KindFloat64:
		if f := a.Value.Float64(); f >= 0 && f < 1e19 && f == math.Trunc(f) {
			a.Value = r.number(a.Value, strconv.FormatFloat(f, 'f', -1, 64))
		}
	default:
	}
	return a
}

// withoutURLCredentials returns what [redaction.Redactor.Error] gives for err. When that panics, as an
// error err wraps does, the text err itself prints is judged as one message; when err's own Error panics
// too, err is returned, and the handler writes its own text for the panic.
func (r *redactor) withoutURLCredentials(err error) error {
	clean := err
	if _, failed := render(func() (string, error) { clean = r.Error(err); return "", nil }); failed == nil {
		return clean
	}
	text, failed := render(func() (string, error) { return err.Error(), nil })
	if failed != nil {
		return err
	}
	return r.Error(errors.New(text))
}

// keyValue returns what replaces v, the resolved value of an attribute whose key is key, a key of
// the redactor with the marker mk, as a string unless the key's Strategy rewrites an array: a string
// and a number rewritten from their text by [redaction.Redactor.KeyText], so a number a mask or
// partial Strategy claims becomes a masked string; for [FormatJSON], a value of kind
// [slog.KindAny] rendered as JSON and rewritten by [redaction.Redactor.KeyJSON]; and mk in place
// of a group, a boolean, a time, a duration, a value whose rendering fails and, for [FormatText], a
// value of kind [slog.KindAny], so a structured value fails closed.
//
// A value of kind [slog.KindAny] under a key whose Strategy writes the marker is not rendered, so
// its MarshalJSON is never called for a result that is discarded. A rendered value holding bytes
// that hold a secret, found as [redactor.jsonAny] finds them, by [redaction.Redactor.DecodeBytes]
// and [redactor.jsonBytes], is replaced by mk: the encoder writes those bytes in base64 or as
// decimal values, where no content Rule sees the secret, and the runes a mask or partial Strategy
// keeps would encode part of it.
func (r *redactor) keyValue(key string, v slog.Value, mk string, format Format) slog.Value {
	switch v.Kind() {
	case slog.KindString, slog.KindInt64, slog.KindUint64, slog.KindFloat64:
		out, _ := r.KeyText(key, v.String())
		return slog.StringValue(out)
	case slog.KindAny:
		if format != FormatJSON || !r.KeyRewrites(key) {
			break
		}
		raw, err := render(func() (string, error) { return encodeJSON(v.Any()) })
		if err != nil || r.DecodeBytes(raw) != raw || len(r.jsonBytes(v.Any())) > 0 {
			break
		}
		out, _ := r.KeyJSON(key, raw)
		var s string
		if json.Unmarshal([]byte(out), &s) == nil {
			return slog.StringValue(s)
		}
		return slog.AnyValue(json.RawMessage(out))
	default:
	}
	return slog.StringValue(mk)
}

// number returns v, an integer value or a float holding an integer, whose decimal form is s, as
// the string the redacted s is when a value rule matches it, so a card number logged as a number
// is redacted as one logged as a string; any other number is returned as it is, of its own kind.
func (r *redactor) number(v slog.Value, s string) slog.Value {
	if !r.HasValueRules() {
		return v
	}
	if out := r.Text(s); out != s {
		return slog.StringValue(out)
	}
	return v
}

// attrs returns as, attributes in the groups path names, each redacted by [redactor.attr].
func (r *redactor) attrs(path []string, as []slog.Attr, format Format) []slog.Attr {
	out := make([]slog.Attr, len(as))
	for i, a := range as {
		out[i] = r.attr(path, a, format)
	}
	return out
}

// anyValue returns v, of kind [slog.KindAny], rendered once in the form the [slog] handler of
// format writes and redacted in that form, so the text checked is the text written.
//
// For [FormatJSON] the form is the error text of an error that is not a [json.Marshaler],
// and the value as a [json.Encoder] encodes it otherwise, a [encoding.TextMarshaler] as its text
// in a JSON string; the encoded value is read as JSON, so a key at any depth has its value
// redacted whatever its type, and it is handed on as a [json.RawMessage], so an object stays an
// object. A string in the encoded value that is the base64 form of bytes holding a secret is
// replaced by those bytes as a JSON string, redacted, by [redaction.Redactor.DecodeBytes]: a [json.Encoder]
// writes a byte slice in base64, at any depth, unless its type is a [json.Marshaler] or a
// [encoding.TextMarshaler], and whatever the value's own marshaling writes is read the same way.
// A byte array the encoder writes as a JSON array of its decimal byte values, at any depth, is
// checked as its bytes, and when they hold a secret that array is replaced by those bytes as a
// JSON string, redacted, by [redactor.jsonBytes]; a value with no such secret is written exactly
// as the encoder writes it.
// For [FormatText] the form is the text of a [encoding.TextAppender] or
// [encoding.TextMarshaler], and the %+v form otherwise, which is the Error or String of an error
// or a [fmt.Stringer]; it is handed on as a string, which the text handler writes as it would
// have written v. A byte slice, which the text handler writes quoted, is checked as its bytes and
// replaced only when they hold a secret. A byte slice or byte array inside the value, which %+v
// writes as its decimal byte values, is checked as its bytes too, and when they hold a secret its
// decimal form is replaced by those bytes, redacted, as a quoted string, by
// [redactor.secretBytes]; a value with no such secret is written exactly as %+v writes it.
//
// The rendered value is a string or a [json.RawMessage], so a handler downstream of a redactor
// with any rule receives text where the record held an error or another value, and cannot
// inspect its type with [errors.As]. A redactor with no rule does not render, and hands the value
// on as it is.
//
// A value whose rendering panics is handed on unchanged, and the handler writes its own panic
// text. A value whose rendering fails has the "!ERROR:" text the handler writes for the failure
// checked, and is replaced by it, redacted, only when that text holds a secret.
func (r *redactor) anyValue(v slog.Value, format Format) slog.Value {
	if format == FormatJSON {
		return r.jsonAny(v)
	}
	return r.textAny(v)
}

// jsonAny is [redactor.anyValue] for [FormatJSON].
func (r *redactor) jsonAny(v slog.Value) slog.Value {
	a := v.Any()
	if err, ok := a.(error); ok {
		if _, jm := a.(json.Marshaler); !jm {
			s, err := render(func() (string, error) { return err.Error(), nil })
			if err != nil {
				return v
			}
			return slog.StringValue(r.Text(s))
		}
	}
	s, err := render(func() (string, error) { return encodeJSON(a) })
	if err != nil {
		return r.failed(v, err)
	}
	for _, sub := range r.jsonBytes(a) {
		s = replaceOutsideStrings(s, sub.form, sub.clean)
	}
	clean := r.JSON(r.DecodeBytes(s))
	if clean != s && !json.Valid([]byte(clean)) {
		return slog.StringValue(clean)
	}
	return slog.AnyValue(json.RawMessage(clean))
}

// textAny is [redactor.anyValue] for [FormatText].
func (r *redactor) textAny(v slog.Value) slog.Value {
	a := v.Any()
	var text func() (string, error)
	switch t := a.(type) {
	case encoding.TextAppender:
		text = func() (string, error) {
			b, err := t.AppendText(nil)
			return string(b), err
		}
	case encoding.TextMarshaler:
		text = func() (string, error) {
			b, err := t.MarshalText()
			return string(b), err
		}
	default:
		if bs, ok := byteSlice(a); ok {
			if clean := r.Text(string(bs)); clean != string(bs) {
				return slog.StringValue(clean)
			}
			return v
		}
		s := fmt.Sprintf("%+v", a)
		for _, sub := range r.secretBytes(a) {
			s = strings.ReplaceAll(s, sub.form, sub.clean)
		}
		return slog.StringValue(r.Text(s))
	}
	s, err := render(text)
	if err != nil {
		return r.failed(v, err)
	}
	return slog.StringValue(r.Text(s))
}

// bytesSub replaces, in the %+v or JSON form of a value, the decimal form of a byte slice or byte
// array whose bytes hold a secret, such as "[67 111 111]" or "[67,111,111]", by clean, those bytes
// redacted and quoted.
type bytesSub struct{ form, clean string }

// secretBytes returns a [bytesSub] for each byte slice and byte array inside a, the value %+v
// prints, whose bytes hold a secret. %+v writes such bytes as their decimal values, which no
// pattern matches. The walk reads what %+v reads: exported and unexported fields, the elements of
// slices and arrays, the keys and values of maps, and what an interface holds, and it follows a
// pointer only at the top, as %+v prints "&{...}" there and an address below. It therefore ends
// whenever %+v does: a value that holds itself through a pointer is cut at that pointer by both,
// and one that holds itself through a map, a slice or an interface %+v cannot print either.
func (r *redactor) secretBytes(a any) []bytesSub {
	v := reflect.ValueOf(a)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	var subs []bytesSub
	r.walkBytes(v, &subs)
	return subs
}

// walkBytes appends to subs a [bytesSub] for each byte slice and byte array in v whose bytes hold
// a secret, as [redactor.secretBytes] walks it. Values are read without Interface, so unexported
// fields are read too.
func (r *redactor) walkBytes(v reflect.Value, subs *[]bytesSub) {
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			if b, clean, ok := r.heldSecret(v); ok {
				*subs = append(*subs, bytesSub{form: fmt.Sprintf("%d", b), clean: strconv.Quote(clean)})
			}
			return
		}
		for i := range v.Len() {
			r.walkBytes(v.Index(i), subs)
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			r.walkBytes(it.Key(), subs)
			r.walkBytes(it.Value(), subs)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			r.walkBytes(v.Field(i), subs)
		}
	case reflect.Interface:
		r.walkBytes(v.Elem(), subs)
	default:
	}
}

// heldSecret returns the bytes of v, a byte slice or byte array, and those bytes redacted by
// [redaction.Redactor.Text], and reports whether they hold a secret. Each element is copied by SetUint, which
// stores the value of a uint8 element whole. Bytes and Copy do not read every such slice or array:
// Bytes refuses an array that is not addressable, and Copy one read through an unexported field.
func (r *redactor) heldSecret(v reflect.Value) (b []byte, clean string, ok bool) {
	b = make([]byte, v.Len())
	dst := reflect.ValueOf(b)
	for i := range b {
		dst.Index(i).SetUint(v.Index(i).Uint())
	}
	clean = r.Text(string(b))
	return b, clean, clean != string(b)
}

// jsonBytes returns a [bytesSub] for each byte array inside a whose bytes hold a secret and which
// a [json.Encoder] writes as a JSON array of its decimal byte values, such as "[67,111,111]",
// with clean those bytes, redacted, as a JSON string. No pattern matches the decimal form. The
// walk reads what the encoder writes, by [jsonWalk.walk].
func (r *redactor) jsonBytes(a any) []bytesSub {
	w := jsonWalk{r: r}
	w.walk(reflect.ValueOf(a))
	return w.subs
}

// writesText reports whether v is, or holds at any depth the encoder reads, a string or composite
// value that is an error, a [fmt.Stringer] or a [fmt.Formatter], whose %+v form is then its own and may leave
// out what its JSON form holds. A [json.RawMessage] does not count: its String is its JSON text.
func writesText(v any) bool {
	var w jsonWalk
	return w.writesText(reflect.ValueOf(v))
}

// hidesFromJSON reports whether v holds, at any depth, something its JSON form leaves out and its
// %+v form may print: a non-zero field that is unexported or tagged `json:"-"`, or one omitzero
// drops by its IsZero method; a field whose JSON name another field of the same object shares; and
// the internals of a value written by its own method. A value that is such a method's and an
// error, a [fmt.Stringer] or a [fmt.Formatter], and an error that is not a [fmt.Formatter], hide
// nothing, as %+v writes their own text.
//
// The walk is for a value [encodeJSON] accepts. The encoder rejects a cycle only in what it reads,
// so the walk reads each pointer, map and slice once, and ends whatever the encoder leaves unread.
func hidesFromJSON(v reflect.Value) bool {
	var w jsonWalk
	return w.hidesFromJSON(v)
}

// jsonWalk is the state of a walk of what a [json.Encoder] reads of a value.
type jsonWalk struct {
	r    *redactor
	subs []bytesSub
	// visited holds every pointer, map and slice the walk has read, so it reads each once and
	// ends on a value that holds itself.
	visited map[jsonVisit]bool
}

// jsonVisit identifies a pointer, map or slice by its address, its type and, for a slice, its
// length: a pointer to a struct and one to its first field share an address, as do two slices of
// one array, and each holds what the other does not.
type jsonVisit struct {
	ptr uintptr
	n   int
	t   reflect.Type
}

// walk appends to w.subs a [bytesSub] for each byte array in v that a [json.Encoder] writes as its
// decimal byte values, following the encoder's rules. A value the encoder writes by its own
// method, as [marshals] reports, is not read. A byte slice is written in base64, which [redaction.Redactor.DecodeBytes] reads,
// or element by element by the methods of its element type. A byte array is written as its
// decimal byte values unless its element type has those methods, the pointer's when the array is
// addressable. A struct is read through the fields the encoder writes, by [jsonField]; a map
// through its values, as a key the encoder accepts is a string, a number or the text of a
// [encoding.TextMarshaler]; a pointer and an interface through what they hold.
func (w *jsonWalk) walk(v reflect.Value) {
	if !v.IsValid() || marshals(v.Type(), v.CanAddr()) || w.seen(v) {
		return
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		t := v.Type()
		if t.Elem().Kind() != reflect.Uint8 {
			for i := range v.Len() {
				w.walk(v.Index(i))
			}
		} else if t.Kind() == reflect.Array && !marshals(t.Elem(), v.CanAddr()) {
			if b, clean, ok := w.r.heldSecret(v); ok {
				quoted, _ := encodeJSON(clean)
				w.subs = append(w.subs, bytesSub{form: strings.ReplaceAll(fmt.Sprintf("%d", b), " ", ","), clean: quoted})
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			w.walk(it.Value())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if jsonField(v.Type().Field(i)) {
				w.walk(v.Field(i))
			}
		}
	case reflect.Pointer, reflect.Interface:
		w.walk(v.Elem())
	default:
	}
}

// writesText is [writesText] for v. A boolean or a number is left out, so a [time.Duration] or a
// named enumeration does not count, and neither does what a nil holds. Map keys are read too: the
// encoder writes a string key as its underlying string, not by its Error or String.
func (w *jsonWalk) writesText(v reflect.Value) bool {
	if v.Kind() <= reflect.Float64 {
		return false
	}
	t := v.Type()
	if t == reflect.TypeFor[json.RawMessage]() || t == reflect.TypeFor[*json.RawMessage]() {
		return false
	}
	if v.Kind() != reflect.Interface && formatsItself(t) {
		return true
	}
	if marshals(t, v.CanAddr()) || w.seen(v) {
		return false
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if w.writesText(v.Index(i)) {
				return true
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if w.writesText(it.Key()) || w.writesText(it.Value()) {
				return true
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if jsonField(t.Field(i)) && w.writesText(v.Field(i)) {
				return true
			}
		}
	case reflect.Pointer, reflect.Interface:
		return w.writesText(v.Elem())
	default:
	}
	return false
}

// hidesFromJSON is [hidesFromJSON] for v.
func (w *jsonWalk) hidesFromJSON(v reflect.Value) bool {
	if v.IsZero() {
		return false
	}
	if t := v.Type(); v.Kind() != reflect.Interface {
		if v.CanInterface() && t.Implements(reflect.TypeFor[error]()) && !t.Implements(reflect.TypeFor[fmt.Formatter]()) {
			return false
		}
		if marshals(t, v.CanAddr()) {
			return !v.CanInterface() || !formatsItself(t)
		}
	}
	if w.seen(v) {
		return false
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if w.hidesFromJSON(v.Index(i)) {
				return true
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if w.hidesFromJSON(it.Key()) || w.hidesFromJSON(it.Value()) {
				return true
			}
		}
	case reflect.Struct:
		return w.structHides(v)
	case reflect.Pointer, reflect.Interface:
		return w.hidesFromJSON(v.Elem())
	default:
	}
	return false
}

// structHides is [hidesFromJSON] for v, a struct. Shared names are looked for first, so the walk
// does not read a field the encoder drops for one.
func (w *jsonWalk) structHides(v reflect.Value) bool {
	t := v.Type()
	if sharesName(t, map[string]bool{}, nil) {
		return true
	}
	for i := range v.NumField() {
		f, field := t.Field(i), v.Field(i)
		switch {
		case field.IsZero():
		case !jsonField(f), omittedAsZero(f, field), w.hidesFromJSON(field):
			return true
		}
	}
	return false
}

// sharesName reports whether two of the fields a [json.Encoder] writes into the object of the
// struct type t, its own and those of the structs it embeds, have one JSON name, of which the
// encoder writes at most one. names holds the names read so far and outer the types that embed t:
// a type that embeds itself shares its names with itself.
func sharesName(t reflect.Type, names map[string]bool, outer []reflect.Type) bool {
	if slices.Contains(outer, t) {
		return true
	}
	outer = append(outer, t)
	for i := range t.NumField() {
		f := t.Field(i)
		if !jsonField(f) {
			continue
		}
		name, options, _ := strings.Cut(f.Tag.Get("json"), ",")
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if name == "" && ft.Kind() == reflect.Struct && (f.Anonymous || slices.Contains(strings.Split(options, ","), "embed")) {
			if sharesName(ft, names, outer) {
				return true
			}
			continue
		}
		if name == "" {
			name = f.Name
		}
		if names[name] {
			return true
		}
		names[name] = true
	}
	return false
}

// omittedAsZero reports whether a [json.Encoder] leaves out v, the non-zero value of the field f,
// because f is tagged omitzero and the IsZero method of v reports true. The encoder calls a method
// of the pointer type too.
func omittedAsZero(f reflect.StructField, v reflect.Value) bool {
	_, options, _ := strings.Cut(f.Tag.Get("json"), ",")
	if !v.CanInterface() || !slices.Contains(strings.Split(options, ","), "omitzero") {
		return false
	}
	if v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	if v.Kind() != reflect.Pointer {
		p := reflect.New(v.Type())
		p.Elem().Set(v)
		v = p
	} else if v.IsNil() {
		return false
	}
	z, ok := v.Interface().(interface{ IsZero() bool })
	return ok && z.IsZero()
}

// formatsItself reports whether t is an error, a [fmt.Stringer] or a [fmt.Formatter], whose text
// fmt writes by its own method.
func formatsItself(t reflect.Type) bool {
	return t.Implements(reflect.TypeFor[error]()) || t.Implements(reflect.TypeFor[fmt.Stringer]()) ||
		t.Implements(reflect.TypeFor[fmt.Formatter]())
}

// seen reports whether v, a pointer, a map or a slice, was read before, and records it as read.
// It reports false for a value of any other kind.
func (w *jsonWalk) seen(v reflect.Value) bool {
	key := jsonVisit{t: v.Type()}
	switch v.Kind() {
	case reflect.Slice:
		key.n = v.Len()
		key.ptr = v.Pointer()
	case reflect.Pointer, reflect.Map:
		key.ptr = v.Pointer()
	default:
		return false
	}
	if w.visited[key] {
		return true
	}
	if w.visited == nil {
		w.visited = map[jsonVisit]bool{}
	}
	w.visited[key] = true
	return false
}

// marshals reports whether a [json.Encoder] writes a value of type t by a method of its own,
// MarshalJSONTo, MarshalJSON, AppendText or MarshalText: when t has one, or when the value is
// addressable and t's pointer type has one.
func marshals(t reflect.Type, addressable bool) bool {
	p := reflect.PointerTo(t)
	return slices.ContainsFunc([]reflect.Type{
		reflect.TypeFor[jsonv2.MarshalerTo](),
		reflect.TypeFor[json.Marshaler](),
		reflect.TypeFor[encoding.TextAppender](),
		reflect.TypeFor[encoding.TextMarshaler](),
	}, func(m reflect.Type) bool { return t.Implements(m) || addressable && p.Implements(m) })
}

// jsonField reports whether a [json.Encoder] reads the struct field f: an exported field, and an
// embedded struct or pointer to a struct whatever its name, whose exported fields the encoder
// writes, unless the field's tag is `json:"-"`. Where the encoder drops a field whose name
// another field at a shallower depth shares, the walk reads it still, and only finds bytes the
// encoded text does not hold.
func jsonField(f reflect.StructField) bool {
	if f.Tag.Get("json") == "-" {
		return false
	}
	t := f.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return f.IsExported() || f.Anonymous && t.Kind() == reflect.Struct
}

// replaceOutsideStrings returns the JSON text s with every occurrence of old that starts outside
// a string replaced by repl; an occurrence inside a string is text the value holds, not a value of
// its own.
func replaceOutsideStrings(s, old, repl string) string {
	var b strings.Builder
	last := 0
	inString, escaped := false, false
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case !inString && strings.HasPrefix(s[i:], old):
			b.WriteString(s[last:i])
			b.WriteString(repl)
			i += len(old)
			last = i
			continue
		}
		i++
	}
	b.WriteString(s[last:])
	return b.String()
}

// failed returns v, whose rendering failed with err, replaced by the "!ERROR:" text a handler
// writes for the failure, redacted, when that text holds a secret, and v unchanged otherwise. A
// rendering that panicked leaves v unchanged.
func (r *redactor) failed(v slog.Value, err error) slog.Value {
	if errors.Is(err, errRenderPanic) {
		return v
	}
	s := "!ERROR:" + err.Error()
	if clean := r.Text(s); clean != s {
		return slog.StringValue(clean)
	}
	return v
}

// errRenderPanic is the error of a rendering that panicked.
var errRenderPanic = errors.New("rendering panicked")

// render returns what f returns, and [errRenderPanic] when f panics: the handler then renders the
// value itself and writes its own text for the panic.
func render(f func() (string, error)) (s string, err error) {
	defer func() {
		if recover() != nil {
			s, err = "", errRenderPanic
		}
	}()
	return f()
}

// encodeJSON returns v encoded as the [slog] JSON handler encodes it, by a [json.Encoder] that
// does not escape HTML, without the trailing newline.
func encodeJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// byteSlice returns a as a byte slice when its underlying type is one, as the [slog] text
// handler tests it.
func byteSlice(a any) ([]byte, bool) {
	if bs, ok := a.([]byte); ok {
		return bs, true
	}
	t := reflect.TypeOf(a)
	if t != nil && t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return reflect.ValueOf(a).Bytes(), true
	}
	return nil, false
}

// redactingHandler is a [slog.Handler] that redacts the message and every attribute of a record,
// and every attribute given to WithAttrs, before handing them to next.
type redactingHandler struct {
	next slog.Handler
	r    *redactor
	// format is the format next writes, which decides the form a value of kind [slog.KindAny]
	// is rendered and redacted in.
	format Format
	// follow is set when next writes through the [slog] default as it is at each record. format
	// is then read from that handler at each record, and every WithAttrs and WithGroup call is
	// kept in ds unredacted and applied to next at each record, its attributes redacted in that
	// format, so a value of kind [slog.KindAny] is rendered in the form the default writes.
	follow bool
	ds     []derivation
	// path holds the names, as written, of the groups this handler opened, outermost first. It is
	// unset in follow mode, where Handle finds it while replaying ds.
	path []string
	// groupMarker is the marker of the outermost group this handler opened that a path Rule claims or
	// whose name, as written, is a key of the redactor or is rewritten by [redaction.Redactor.Name], as
	// [redactor.groupMarker] returns it. Every attribute under that group, given to WithAttrs or
	// held by a record, has its value replaced by the marker, as a [slog.Group] attribute under
	// such a key is replaced whole: the name is rewritten by [redaction.Redactor.Name] and no
	// longer tells a handler or writer downstream that the group holds a secret. The key of each
	// of those attributes is kept, redacted by [redaction.Redactor.Name] as any attribute name is,
	// so a key no Rule recognises reaches downstream as written: an attribute key is a name, never
	// a carrier of a credential. It is unset in follow mode, where Handle finds it while replaying
	// ds.
	groupMarker string
}

// newRedactingHandler returns a handler that redacts with r and writes through next, a [slog]
// handler of format: [slog.JSONHandler] for [FormatJSON] and [slog.TextHandler] otherwise.
func newRedactingHandler(next slog.Handler, r *redactor, format Format) slog.Handler {
	return &redactingHandler{next: next, r: r, format: format}
}

// newFollowingHandler returns a handler that redacts with r and writes through next, which
// writes through the [slog] default as it is at each record, in the format of that default.
func newFollowingHandler(next slog.Handler, r *redactor) slog.Handler {
	return &redactingHandler{next: next, r: r, follow: true}
}

// defaultFormat returns the format the handler of [slog.Default] writes a value of kind
// [slog.KindAny] in: that of a redacting handler of this package, [FormatJSON] for a
// [slog.JSONHandler], and [FormatText] for any other handler. The handler of a [Logger] reports
// the format of the redacting handler beneath its enrichment.
func defaultFormat() Format {
	switch h := unwrapExecctx(slog.Default().Handler()).(type) {
	case *redactingHandler:
		return h.format
	case *slog.JSONHandler:
		return FormatJSON
	default:
		return FormatText
	}
}

// Enabled reports whether next handles records at level.
func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle hands next a copy of rec with its message and attributes redacted.
func (h *redactingHandler) Handle(ctx context.Context, rec slog.Record) error {
	next, format := h.next, h.format
	mk, path := h.groupMarker, h.path
	if h.follow {
		format = defaultFormat()
		for _, d := range h.ds {
			if d.group != "" {
				mk = h.r.groupMarker(mk, path, d.group)
				path = within(path, d.group)
				next = next.WithGroup(h.r.Name(d.group))
			} else {
				next = next.WithAttrs(h.r.scoped(path, d.attrs, mk, format))
			}
		}
	}
	out := slog.NewRecord(rec.Time, rec.Level, h.r.message(rec.Message), rec.PC)
	rec.Attrs(func(a slog.Attr) bool {
		if mk == "" {
			out.AddAttrs(h.r.attr(path, a, format))
		} else {
			out.AddAttrs(h.r.scoped(path, []slog.Attr{a}, mk, format)...)
		}
		return true
	})
	return next.Handle(ctx, out)
}

// groupMarker returns mk, the marker of an enclosing group, when it is set, and otherwise the
// marker of the group name, opened in the groups path names, when a path Rule claims it or its name
// as written is a key of the redactor, the marker "[REDACTED]"
// when [redaction.Redactor.Name] rewrites the name, or "" when it does neither. A rewritten name
// scopes its members like a key: a handler beneath this one sees only the rewritten name and
// cannot apply a key Rule of its own to the name as written, so members it would withhold under
// that name reach it unscoped otherwise.
func (r *redactor) groupMarker(mk string, path []string, name string) string {
	if mk != "" || name == "" {
		return mk
	}
	if r.HasPathRules() {
		if mk, ok := r.claimed(within(path, name)); ok {
			return mk
		}
	}
	if mk, ok := r.KeyMarker(name); ok {
		return mk
	}
	if r.Name(name) != name {
		return untagged
	}
	return ""
}

// scoped returns as, attributes in the groups path names, redacted by [redactor.attr], or, when mk
// is set, as attributes of a group a Rule claims by its name or its key path: each with its key redacted by [redaction.Redactor.Name]
// and its value replaced by mk. Only the values take mk: a key no Rule recognises is kept as
// written, as a key is a name and never a carrier of a credential. An attribute a [slog] handler
// ignores once its value is resolved, a zero attribute or an empty group, is dropped, and the
// members of an inline group, a group with an empty key, take its place, as a [slog] handler
// writes them, each scoped in turn.
func (r *redactor) scoped(path []string, as []slog.Attr, mk string, format Format) []slog.Attr {
	if mk == "" {
		return r.attrs(path, as, format)
	}
	out := make([]slog.Attr, 0, len(as))
	for _, a := range as {
		switch v := a.Value.Resolve(); {
		case slog.Attr{Key: a.Key, Value: v}.Equal(slog.Attr{}):
		case v.Kind() == slog.KindGroup && len(v.Group()) == 0:
		case a.Key == "" && v.Kind() == slog.KindGroup:
			out = append(out, r.scoped(path, v.Group(), mk, format)...)
		default:
			out = append(out, slog.String(r.Name(a.Key), mk))
		}
	}
	return out
}

// WithAttrs returns a handler whose next carries attrs, redacted.
func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if h.follow {
		if len(attrs) == 0 {
			return h
		}
		return h.derive(derivation{attrs: slices.Clone(attrs)})
	}
	return &redactingHandler{next: h.next.WithAttrs(h.r.scoped(h.path, attrs, h.groupMarker, h.format)), r: h.r, format: h.format,
		path: h.path, groupMarker: h.groupMarker}
}

// WithGroup returns a handler whose next opens the group name, redacted by
// [redaction.Redactor.Name]. When a path Rule claims the group, or name, as written, is a key of
// the redactor, every attribute
// under the group has its value replaced by that Rule's marker, and by the marker "[REDACTED]"
// when name is no key but [redaction.Redactor.Name] rewrites it; its key is redacted by
// [redaction.Redactor.Name] like any attribute name, so a key no Rule recognises is kept.
func (h *redactingHandler) WithGroup(name string) slog.Handler {
	if h.follow {
		if name == "" {
			return h
		}
		return h.derive(derivation{group: name})
	}
	return &redactingHandler{next: h.next.WithGroup(h.r.Name(name)), r: h.r, format: h.format,
		path: within(h.path, name), groupMarker: h.r.groupMarker(h.groupMarker, h.path, name)}
}

// derive returns a following handler with d recorded after h's derivations.
func (h *redactingHandler) derive(d derivation) *redactingHandler {
	return &redactingHandler{next: h.next, r: h.r, follow: true, ds: append(slices.Clip(h.ds), d)}
}
