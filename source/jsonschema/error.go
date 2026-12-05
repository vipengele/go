package jsonschema

import "reflect"

// Error reports a type the generator does not understand. Type is the type
// found at Path, the Go field path from the root: the root's type name, then
// ".Field" for a field, "[]" for an element and "{}" for a map value.
type Error struct {
	Type   reflect.Type
	Path   string
	Reason string
}

func (e *Error) Error() string {
	typ := "<nil>"
	if e.Type != nil {
		typ = e.Type.String()
	}
	if e.Path == "" {
		return "jsonschema: " + typ + ": " + e.Reason
	}
	return "jsonschema: " + e.Path + ": " + typ + ": " + e.Reason
}
