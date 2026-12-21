package redaction

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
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
// is. A key of a map is a JSON property name, an element of a slice adds no key path segment, and
// a claimed value takes the Strategy as [Redactor.JSONBytes] gives it, a claimed map the typed
// marker as a string. Keys that redact to the same name collapse into one entry.
//
// A v that holds any other type, such as a struct, a pointer, a channel or a number that is not
// finite, returns a nil Value and an error that wraps [ErrCannotRedact]: a redactor does not hand
// back content it cannot judge.
func (r *Redactor) Value(v any) (Result[any], error) {
	w := &valueWalker{r: r}
	out, err := w.value(false, "", v)
	if err != nil {
		return Result[any]{}, err
	}
	return Result[any]{Value: out, Redacted: w.redacted}, nil
}

// valueWalker rewrites a decoded value; keys is the key path of the node being read.
type valueWalker struct {
	r        *Redactor
	keys     []string
	redacted bool
}

// refuse returns the refusal of v, a value of a type it cannot judge.
func refuse(v any) error {
	return fmt.Errorf("%w: a value of type %T", ErrCannotRedact, v)
}

// value returns the copy of v, the node at w.keys, which is the value of key when keyed is set.
func (w *valueWalker) value(keyed bool, key string, v any) (any, error) {
	if st, ok := w.r.claim(w.keys, keyed, key); ok {
		raw, err := marshalJSON(v)
		if err != nil {
			return nil, refuse(v)
		}
		repl := w.r.claimedJSON(st, raw)
		if !bytes.Equal(raw, repl) {
			w.redacted = true
		}
		return decodeJSON(repl)
	}
	switch v := v.(type) {
	case nil, bool:
		return v, nil
	case string:
		return w.scalar(quoteJSON(v), v)
	case json.Number:
		return w.scalar(v.String(), v)
	case float64:
		raw, err := marshalJSON(v)
		if err != nil {
			return nil, refuse(v)
		}
		return w.scalar(string(raw), v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			name, c, err := w.entry(k, e)
			if err != nil {
				return nil, err
			}
			out[name] = c
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			c, err := w.value(false, "", e)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	case map[string]string:
		out := make(map[string]string, len(v))
		for k, e := range v {
			name, c, err := w.entry(k, e)
			if err != nil {
				return nil, err
			}
			if out[name], err = asString(c); err != nil {
				return nil, err
			}
		}
		return out, nil
	case map[string][]string:
		out := make(map[string][]string, len(v))
		for k, e := range v {
			name, c, err := w.entry(k, e)
			if err != nil {
				return nil, err
			}
			if out[name], err = asStrings(c); err != nil {
				return nil, err
			}
		}
		return out, nil
	case []string:
		out := make([]string, len(v))
		for i, e := range v {
			c, err := w.value(false, "", e)
			if err != nil {
				return nil, err
			}
			out[i], err = asString(c)
			if err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return w.named(v)
}

// scalar returns same, a string or number whose JSON text is raw, or its copy rewritten by the
// content Rules as [Redactor.JSON] rewrites it.
func (w *valueWalker) scalar(raw string, same any) (any, error) {
	out := w.r.JSON(raw)
	if out == raw {
		return same, nil
	}
	if !json.Valid([]byte(out)) {
		return nil, fmt.Errorf("%w: a redacted value is not JSON", ErrCannotRedact)
	}
	w.redacted = true
	return decodeJSON([]byte(out))
}

// named walks v as the plain map or slice its type is made of, and returns the copy as the type v
// has, or refuses a v that is none.
func (w *valueWalker) named(v any) (any, error) {
	rv := reflect.ValueOf(v)
	for _, t := range plainTypes() {
		if rv.IsValid() && rv.Type() != t && rv.CanConvert(t) {
			out, err := w.value(false, "", rv.Convert(t).Interface())
			if err != nil {
				return nil, err
			}
			return reflect.ValueOf(out).Convert(rv.Type()).Interface(), nil
		}
	}
	return nil, refuse(v)
}

// entry returns the copy of the member k of a map, named as [Redactor.Name] names it, and walks
// its value e at the key path holding k as written.
func (w *valueWalker) entry(k string, e any) (string, any, error) {
	name := w.r.Name(k)
	if name != k {
		w.redacted = true
	}
	w.keys = append(w.keys, k)
	c, err := w.value(true, k, e)
	w.keys = w.keys[:len(w.keys)-1]
	return name, c, err
}

// asStrings returns v, a copy of a []string, as one: a claimed list comes back as a []any of strings.
func asStrings(v any) ([]string, error) {
	if l, ok := v.([]string); ok {
		return l, nil
	}
	es, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: a redacted list is not strings", ErrCannotRedact)
	}
	out := make([]string, len(es))
	for i, e := range es {
		s, err := asString(e)
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

// asString returns v, which a Strategy leaves a string when it replaces a string.
func asString(v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%w: a redacted value is not a string", ErrCannotRedact)
	}
	return s, nil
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
