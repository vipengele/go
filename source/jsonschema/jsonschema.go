package jsonschema

import "reflect"

// Generate returns the schema of the JSON that encoding/json writes for a
// value of type t. The bytes depend only on t, so the same type always yields
// the same file. A type Generate does not understand fails with an *Error.
func Generate(t reflect.Type) ([]byte, error) {
	if t == nil {
		return nil, &Error{Reason: "the type is nil"}
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	g := newGenerator()
	root, err := g.value(t, t.Name())
	if err != nil {
		return nil, err
	}
	if err := nameDefs(g.defs); err != nil {
		return nil, err
	}
	return document{root: root, defs: g.defs}.encode()
}

// For returns the schema of type T, as Generate does for reflect.TypeFor[T]().
func For[T any]() ([]byte, error) {
	return Generate(reflect.TypeFor[T]())
}
