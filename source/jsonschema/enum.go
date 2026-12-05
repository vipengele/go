package jsonschema

import (
	"reflect"
	"slices"
)

// Enum is the Enum source of a named string type: JSONSchemaEnum returns the
// values the type allows, its own constants, in the order the schema lists
// them. Every field, element and map key of the type inherits them.
//
// The generator finds the method by name on the type and calls it on the zero
// value, so the method must have a value receiver and the exact signature
// func() []T. The list must not be empty or repeat a value. The type must be
// of string kind and must have no json.Marshaler or encoding.TextMarshaler:
// a marshaler can write something other than the enum's strings, so such a
// type implements [Schemer] instead.
type Enum[T ~string] interface {
	JSONSchemaEnum() []T
}

const enumMethod = "JSONSchemaEnum"

// enumSchema returns the schema of t when it declares an Enum source, nil when
// it does not, and an error when the declaration is not one the generator can
// honour. t has no marshaler.
func enumSchema(t reflect.Type, path string) (*schema, error) {
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface:
		return nil, nil
	}
	m, ok := t.MethodByName(enumMethod)
	if !ok {
		if _, onPointer := reflect.PointerTo(t).MethodByName(enumMethod); onPointer {
			return nil, fail(t, path, enumMethod+" has a pointer receiver, so it is not part of the type's own method set: declare it on the value type")
		}
		return nil, nil
	}
	if t.Kind() != reflect.String {
		return nil, fail(t, path, "it declares "+enumMethod+" but is not of string kind, and only a named string type has an Enum source")
	}
	if mt := m.Type; mt.NumIn() != 1 || mt.NumOut() != 1 || mt.Out(0) != reflect.SliceOf(t) {
		return nil, fail(t, path, enumMethod+" must have the signature func() []"+t.String())
	}
	out, err := callMethod(reflect.Zero(t).MethodByName(enumMethod))
	if err != nil {
		return nil, fail(t, path, enumMethod+" "+err.Error())
	}
	if out.Len() == 0 {
		return nil, fail(t, path, enumMethod+" returns no values")
	}
	values := make([]string, out.Len())
	for i := range values {
		values[i] = out.Index(i).String()
		if slices.Contains(values[:i], values[i]) {
			return nil, fail(t, path, enumMethod+" returns "+string(quote(values[i]))+" more than once")
		}
	}
	return &schema{types: []string{"string"}, enum: values}, nil
}
