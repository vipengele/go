package jsonschema

import (
	"encoding"
	"encoding/json"
	"math"
	"reflect"
)

// generator converts types to schema nodes. defs holds every defined type
// reached, in the order it was first met, and index finds one by its type.
type generator struct {
	defs  []*def
	index map[reflect.Type]*def
}

func newGenerator() *generator {
	return &generator{index: map[reflect.Type]*def{}}
}

func fail(t reflect.Type, path, reason string) error {
	return &Error{Type: t, Path: path, Reason: reason}
}

func joinPath(path string, names ...string) string {
	for _, n := range names {
		if path == "" {
			path = n
		} else {
			path += "." + n
		}
	}
	return path
}

// canBeNull reports whether encoding/json writes a value of type t as null:
// a pointer, slice, map or interface. A slice or map with a marshaler is
// written by the marshaler, nil or not, and only a nil pointer is null.
func canBeNull(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface:
		return true
	case reflect.Slice, reflect.Map:
		return marshaler(t) == ""
	}
	return false
}

// canBeNull reports whether encoding/json can write the field as null.
// omitempty and omitzero omit a nil, but not a pointer to one, and omitzero
// alone leaves a nil slice or map with its own IsZero to that method, whose
// answer is not known from the type.
func (f field) canBeNull() bool {
	switch {
	case !f.omitEmpty && !f.omitZero:
		return canBeNull(f.typ)
	case f.typ.Kind() == reflect.Pointer:
		return canBeNull(f.typ.Elem())
	case f.omitEmpty:
		return false
	}
	return canBeNull(f.typ) && reflect.PointerTo(f.typ).Implements(reflect.TypeFor[interface{ IsZero() bool }]())
}

// withNull returns s widened to accept null: a $ref or a raw schema becomes an
// anyOf of it and null, a schema with a type gains null in its type array, and
// a schema that constrains nothing already accepts it.
func withNull(s *schema) *schema {
	switch {
	case s.ref != nil, s.raw != nil:
		return &schema{anyOf: []*schema{s, {types: []string{"null"}}}}
	case len(s.types) > 0:
		out := *s
		out.types = append(append([]string(nil), s.types...), "null")
		return &out
	}
	return s
}

// marshaler names the marshaling interface t implements on its value or its
// pointer, or returns "".
func marshaler(t reflect.Type) string {
	if t.Kind() == reflect.Interface {
		return ""
	}
	pt := reflect.PointerTo(t)
	switch {
	case pt.Implements(reflect.TypeFor[json.Marshaler]()):
		return "json.Marshaler"
	case pt.Implements(reflect.TypeFor[encoding.TextMarshaler]()):
		return "encoding.TextMarshaler"
	}
	return ""
}

func isDefined(t reflect.Type) bool {
	return t.PkgPath() != "" && t.Name() != ""
}

// custom returns the schema a type declares for itself: its Schemer's, or its
// Enum source's. It returns nil for a type whose JSON form is its reflected
// shape, and an error for a marshaler type with no Schemer, a Schemer on a
// type with no marshaler, and an Enum source the generator cannot honour. The
// known table is consulted before it.
func custom(t reflect.Type, path string) (*schema, error) {
	if m := marshaler(t); m != "" {
		return marshalerSchema(t, m, path)
	}
	if hasSchemer(t) {
		return nil, fail(t, path, "it implements "+schemerMethod+"() but has no json.Marshaler or encoding.TextMarshaler, so its JSON form is its reflected shape and a second description could only diverge from it")
	}
	return enumSchema(t, path)
}

// value returns the schema of t without null: pointers are followed, a
// defined type becomes a $ref to its def. A position that can be null widens
// the result with withNull.
func (g *generator) value(t reflect.Type, path string) (*schema, error) {
	if s, ok := known(t); ok {
		return s, nil
	}
	if d, ok := g.index[t]; ok {
		return &schema{ref: d}, nil
	}
	body, err := custom(t, path)
	if err != nil {
		return nil, err
	}
	if !isDefined(t) {
		if body != nil {
			return body, nil
		}
		return g.shape(t, path)
	}
	d := &def{typ: t, path: path}
	g.index[t] = d
	g.defs = append(g.defs, d)
	if body == nil {
		if body, err = g.shape(t, path); err != nil {
			return nil, err
		}
	}
	d.body = body
	return &schema{ref: d}, nil
}

// element returns the schema of an element, a map value or a field of type
// t, which accepts null where t can be null.
func (g *generator) element(t reflect.Type, path string) (*schema, error) {
	s, err := g.value(t, path)
	if err != nil {
		return nil, err
	}
	if canBeNull(t) {
		s = withNull(s)
	}
	return s, nil
}

func (g *generator) shape(t reflect.Type, path string) (*schema, error) {
	switch k := t.Kind(); k {
	case reflect.Bool:
		return &schema{types: []string{"boolean"}}, nil
	case reflect.String:
		return &schema{types: []string{"string"}}, nil
	case reflect.Float32, reflect.Float64:
		return &schema{types: []string{"number"}}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return integer(k), nil
	case reflect.Interface:
		if t.NumMethod() > 0 {
			return nil, fail(t, path, "a non-empty interface has no JSON form to describe")
		}
		return &schema{}, nil
	case reflect.Pointer:
		return g.value(t.Elem(), path)
	case reflect.Struct:
		return g.structShape(t, path)
	case reflect.Array:
		items, err := g.element(t.Elem(), path+"[]")
		if err != nil {
			return nil, err
		}
		n := t.Len()
		return &schema{types: []string{"array"}, items: items, minItems: &n, maxItems: &n}, nil
	case reflect.Slice:
		if e := t.Elem(); e.Kind() == reflect.Uint8 && marshaler(e) == "" {
			return &schema{types: []string{"string"}, contentEncoding: "base64"}, nil
		}
		items, err := g.element(t.Elem(), path+"[]")
		if err != nil {
			return nil, err
		}
		return &schema{types: []string{"array"}, items: items}, nil
	case reflect.Map:
		return g.mapShape(t, path)
	case reflect.Chan:
		return nil, fail(t, path, "a channel has no JSON form")
	case reflect.Func:
		return nil, fail(t, path, "a function has no JSON form")
	case reflect.Complex64, reflect.Complex128:
		return nil, fail(t, path, "a complex number has no JSON form")
	case reflect.UnsafePointer:
		return nil, fail(t, path, "unsafe.Pointer has no JSON form")
	default:
		return nil, fail(t, path, "its kind has no JSON form")
	}
}

func (g *generator) structShape(t reflect.Type, path string) (*schema, error) {
	s := &schema{types: []string{"object"}}
	for _, f := range structFields(t) {
		fp := joinPath(path, f.goPath...)
		if f.optionErr != "" {
			return nil, fail(f.typ, fp, f.optionErr)
		}
		fs, err := g.value(f.typ, fp)
		if err != nil {
			return nil, err
		}
		if f.canBeNull() {
			fs = withNull(fs)
		}
		if f.description != "" {
			// fs may be shared, so the description goes on a copy.
			described := *fs
			described.description = f.description
			fs = &described
		}
		s.properties = append(s.properties, property{name: f.name, schema: fs})
		if f.required() {
			s.required = append(s.required, f.name)
		}
	}
	return s, nil
}

// required reports whether encoding/json always writes the field.
func (f field) required() bool {
	switch {
	case f.viaPointer, f.omitZero, f.typ.Kind() == reflect.Pointer:
		return false
	case f.omitEmpty:
		// A struct is never empty, and an array only when it has no element.
		switch f.typ.Kind() {
		case reflect.Struct:
			return true
		case reflect.Array:
			return f.typ.Len() > 0
		}
		return false
	}
	return true
}

func (g *generator) mapShape(t reflect.Type, path string) (*schema, error) {
	key := t.Key()
	s := &schema{types: []string{"object"}}
	switch k := key.Kind(); {
	case k == reflect.String:
		if m := marshaler(key); m != "" {
			return nil, fail(t, path, "its key type "+key.String()+" implements "+m)
		}
		if _, inTable := known(key); isDefined(key) && !inTable {
			ref, err := g.value(key, path)
			if err != nil {
				return nil, err
			}
			s.propertyNames = ref
		}
	case isInteger(k):
		if reflect.PointerTo(key).Implements(reflect.TypeFor[encoding.TextMarshaler]()) {
			return nil, fail(t, path, "its integer key type "+key.String()+" implements encoding.TextMarshaler, which encoding/json writes in place of the number")
		}
		pattern := `^-?(0|[1-9][0-9]*)$`
		if k >= reflect.Uint && k <= reflect.Uintptr {
			pattern = `^(0|[1-9][0-9]*)$`
		}
		s.propertyNames = &schema{pattern: pattern}
	default:
		return nil, fail(t, path, "its key type "+key.String()+" is neither a string nor an integer kind")
	}
	val, err := g.element(t.Elem(), path+"{}")
	if err != nil {
		return nil, err
	}
	s.additionalProperties = val
	return s, nil
}

func isInteger(k reflect.Kind) bool {
	return k >= reflect.Int && k <= reflect.Uintptr
}

// integer returns the schema of an integer kind with its exact range. int,
// uint and uintptr have no maximum, since their width is the platform's.
func integer(k reflect.Kind) *schema {
	s := &schema{types: []string{"integer"}}
	switch k {
	case reflect.Int8:
		s.minimum, s.maximum = signedBound(math.MinInt8), signedBound(math.MaxInt8)
	case reflect.Int16:
		s.minimum, s.maximum = signedBound(math.MinInt16), signedBound(math.MaxInt16)
	case reflect.Int32:
		s.minimum, s.maximum = signedBound(math.MinInt32), signedBound(math.MaxInt32)
	case reflect.Int64:
		s.minimum, s.maximum = signedBound(math.MinInt64), signedBound(math.MaxInt64)
	case reflect.Uint8:
		s.minimum, s.maximum = unsignedBound(0), unsignedBound(math.MaxUint8)
	case reflect.Uint16:
		s.minimum, s.maximum = unsignedBound(0), unsignedBound(math.MaxUint16)
	case reflect.Uint32:
		s.minimum, s.maximum = unsignedBound(0), unsignedBound(math.MaxUint32)
	case reflect.Uint64:
		s.minimum, s.maximum = unsignedBound(0), unsignedBound(math.MaxUint64)
	case reflect.Uint, reflect.Uintptr:
		s.minimum = unsignedBound(0)
	}
	return s
}
