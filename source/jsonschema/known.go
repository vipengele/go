package jsonschema

import (
	"encoding/json"
	"reflect"
	"time"
)

// known returns the schema of a standard-library type whose JSON form differs
// from what its kind suggests, matched by exact type: a type defined over one
// of them is not in the table. Each call returns a schema of its own, which
// the caller may widen.
func known(t reflect.Type) (*schema, bool) {
	switch t {
	case reflect.TypeFor[time.Time]():
		return &schema{types: []string{"string"}, format: "date-time"}, true
	case reflect.TypeFor[time.Duration]():
		return integer(reflect.Int64), true
	case reflect.TypeFor[json.RawMessage]():
		return &schema{}, true
	case reflect.TypeFor[json.Number]():
		return &schema{types: []string{"number"}}, true
	}
	return nil, false
}
