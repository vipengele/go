package redaction

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// plainTypes returns the types a named map or slice converts to, so http.Header, url.Values and the
// like are walked as the types they are made of.
func plainTypes() []reflect.Type {
	return []reflect.Type{
		reflect.TypeFor[map[string]any](),
		reflect.TypeFor[[]any](),
		reflect.TypeFor[map[string]string](),
		reflect.TypeFor[map[string][]string](),
		reflect.TypeFor[[]string](),
	}
}

// Value returns a copy of v, a decoded JSON value, with every secret the Rules of r find replaced,
// and reports whether anything was replaced. It applies the rules [Redactor.JSONBytes] applies to
// the same document: v is a map[string]any, []any, string, [json.Number], float64, bool or nil as a
// [json.Decoder] yields them, or a map[string]string, map[string][]string or []string, of which
// [net/http.Header] and [net/url.Values] are named types; a named type is returned as the type it
// is. A key of a map is a JSON property name, an element of a slice adds no key path segment, and a
// claimed value takes the Strategy as [Redactor.JSONBytes] gives it, a claimed map the typed marker
// as a string. An unclaimed string holding a token after a prefix that JSON writes with an escape
// takes the marker whole, and a number a prefix Rule matches takes that Rule's marker whole, as a
// string, as there. Keys that redact to the same name collapse into one entry, that of the last of
// them in sorted order, the one a decoder keeps of the duplicates [Redactor.JSONBytes] writes for the
// map as [encoding/json] marshals it. A nil slice, claimed or not, and a nil map no Rule claims hold no content and come back as the nil they are, with
// nothing reported replaced; a claimed nil map takes the marker.
//
// A v that holds any other type, claimed or not, such as a struct, a pointer, a channel, a number
// that is not finite or a [json.Number] that is not a JSON number, returns a nil Value and an error
// that wraps [ErrCannotRedact]: a redactor does not hand back content it cannot judge, and no
// method of such a type is called. So does a v whose maps and slices nest deeper than 10000 levels,
// the bound of [Redactor.JSONBytes], as one that holds itself does.
func (r *Redactor) Value(v any) (Result[any], error) {
	w := &valueWalker{r: r, paths: newPathSets(r.paths)}
	out, err := w.value(false, "", "", v)
	if err != nil {
		return Result[any]{}, err
	}
	return Result[any]{Value: out, Redacted: w.redacted}, nil
}

// valueWalker rewrites a decoded value; paths is the match of the path Rules at the node being read.
type valueWalker struct {
	r        *Redactor
	paths    pathSets
	redacted bool
	// depth is the number of maps and slices being read.
	depth int
}

// enter counts a map or slice being read and refuses one nested past maxJSONDepth, as a value that
// holds itself is: the walker recurses once per level, and exhausting the stack is fatal.
func (w *valueWalker) enter() error {
	if w.depth >= maxJSONDepth {
		return fmt.Errorf("%w: nesting deeper than %d", ErrCannotRedact, maxJSONDepth)
	}
	w.depth++
	return nil
}

// refuse returns the refusal of v, a value of a type it cannot judge.
func refuse(v any) error {
	return fmt.Errorf("%w: a value of type %T", ErrCannotRedact, v)
}

// value returns the copy of v, the node w.paths is at, which when keyed is set is the value of
// the key written as key and emitted as name.
func (w *valueWalker) value(keyed bool, key, name string, v any) (any, error) {
	if st, ok := w.r.claim(&w.paths, keyed, key, name); ok {
		return w.claimed(st, v)
	}
	return w.unclaimed(v)
}

// unclaimed returns the copy of v, a node no Rule claims, with what the Rules find in it replaced.
func (w *valueWalker) unclaimed(v any) (any, error) {
	switch v := v.(type) {
	case nil, bool:
		return v, nil
	case string:
		return w.scalar(quoteJSON(v), w.r.stringJSON(v), v)
	case json.Number, float64:
		raw, err := marshalJSON(v)
		if err != nil {
			return nil, refuse(v)
		}
		return w.scalar(string(raw), w.r.numberJSON(string(raw)), v)
	case map[string]any:
		return walkMap(w, v)
	case map[string]string:
		return walkMap(w, v)
	case map[string][]string:
		return walkMap(w, v)
	case []any:
		return walkSlice(w, v, w.element)
	case []string:
		return walkSlice(w, v, w.element)
	}
	return named(v, w.unclaimed)
}

// element returns the copy of e, an element of a slice no Rule claims, at the key path of the slice.
func (w *valueWalker) element(e any) (any, error) { return w.value(false, "", "", e) }

// claimed returns what st puts in place of v, a node a Rule claims, as [jsonRewriter.claimed] does:
// each element of a slice claimed in turn, a string or number rewritten by [Redactor.claimedText], and
// the marker of st in place of a map, a bool or nil.
func (w *valueWalker) claimed(st Strategy, v any) (any, error) {
	switch v := v.(type) {
	case nil, bool:
		w.redacted = true
		return st.marker(), nil
	case string:
		return w.claimedText(st, v), nil
	case json.Number, float64:
		raw, err := marshalJSON(v)
		if err != nil {
			return nil, refuse(v)
		}
		return w.claimedText(st, string(raw)), nil
	case map[string]any:
		return claimedMap(w, st, v)
	case map[string]string:
		return claimedMap(w, st, v)
	case map[string][]string:
		return claimedMap(w, st, v)
	}
	each := func(e any) (any, error) { return w.claimed(st, e) }
	switch v := v.(type) {
	case []any:
		return walkSlice(w, v, each)
	case []string:
		return walkSlice(w, v, each)
	}
	return named(v, each)
}

// claimedText returns text, a claimed string or the text of a claimed number, rewritten by st.
func (w *valueWalker) claimedText(st Strategy, text string) string {
	out := w.r.claimedText(st, text)
	if out != text {
		w.redacted = true
	}
	return out
}

// claimedMap returns the marker of st, which replaces the claimed map m, once every value m holds is
// known to be of a type the walker judges.
func claimedMap[T any](w *valueWalker, st Strategy, m map[string]T) (any, error) {
	if err := w.enter(); err != nil {
		return nil, err
	}
	defer func() { w.depth-- }()
	for _, e := range m {
		if _, err := w.claimed(Strategy{}, e); err != nil {
			return nil, err
		}
	}
	w.redacted = true
	return st.marker(), nil
}

// walkMap returns the copy of m, a map no Rule claims, with each member as [valueWalker.entry]
// returns it.
func walkMap[T any](w *valueWalker, m map[string]T) (any, error) {
	if m == nil {
		return m, nil
	}
	if err := w.enter(); err != nil {
		return nil, err
	}
	defer func() { w.depth-- }()
	out := make(map[string]T, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		name, c, err := w.entry(k, m[k])
		if err != nil {
			return nil, err
		}
		if out[name], err = as[T](c); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// walkSlice returns the copy of s with each element as walk returns it.
func walkSlice[T any](w *valueWalker, s []T, walk func(any) (any, error)) (any, error) {
	if s == nil {
		return s, nil
	}
	if err := w.enter(); err != nil {
		return nil, err
	}
	defer func() { w.depth-- }()
	out := make([]T, len(s))
	for i, e := range s {
		c, err := walk(e)
		if err != nil {
			return nil, err
		}
		if out[i], err = as[T](c); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// scalar returns same, a string or number whose JSON text is raw, or the value of out, the JSON text
// the content Rules make of raw, when they change it.
func (w *valueWalker) scalar(raw, out string, same any) (any, error) {
	if out == raw {
		return same, nil
	}
	if !json.Valid([]byte(out)) {
		return nil, fmt.Errorf("%w: a redacted value is not JSON", ErrCannotRedact)
	}
	w.redacted = true
	return decodeJSON([]byte(out))
}

// named returns what walk returns for v as the plain map or slice its type is made of, as the type v
// has unless a marker replaces it, or refuses a v that is none.
func named(v any, walk func(any) (any, error)) (any, error) {
	rv := reflect.ValueOf(v)
	for _, t := range plainTypes() {
		if rv.Type() != t && rv.CanConvert(t) {
			out, err := walk(rv.Convert(t).Interface())
			if err != nil {
				return nil, err
			}
			if ov := reflect.ValueOf(out); ov.Type() == t {
				return ov.Convert(rv.Type()).Interface(), nil
			}
			return out, nil
		}
	}
	return nil, refuse(v)
}

// entry returns the copy of the member k of a map, named as [Redactor.Name] names it, and walks
// its value e at the key path holding k both as written and as redacted.
func (w *valueWalker) entry(k string, e any) (string, any, error) {
	name := w.r.Name(k)
	if name != k {
		w.redacted = true
	}
	w.paths.push(k, name)
	c, err := w.value(true, k, name, e)
	w.paths.pop()
	return name, c, err
}

// as returns v, the copy of a member or element of type T, as a T. A nil v is the nil an any holds.
func as[T any](v any) (T, error) {
	t, ok := v.(T)
	if !ok && v != nil {
		return t, fmt.Errorf("%w: a redacted value is a %T", ErrCannotRedact, v)
	}
	return t, nil
}

// marshalJSON returns v as JSON text without escaping HTML.
func marshalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// decodeJSON returns the value of raw, one JSON value, with numbers as [json.Number].
func decodeJSON(raw []byte) (any, error) {
	var v any
	if err := newJSONDecoder(raw).Decode(&v); err != nil {
		return nil, fmt.Errorf("%w: a redacted value is not JSON", ErrCannotRedact)
	}
	return v, nil
}
