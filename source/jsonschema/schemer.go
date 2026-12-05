package jsonschema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// Schemer is implemented by a type that has a json.Marshaler or
// encoding.TextMarshaler and describes the JSON that marshaler writes.
// JSONSchema returns a JSON Schema object for it, on the type or its pointer;
// the generator calls it on the zero value.
//
// The object must not contain $ref or $defs, since the generator names and
// collects the definitions itself; a property named $ref or $defs directly
// under properties is allowed. Its keys are written in the order given. The
// type stays a named definition holding the object.
//
// A type without a marshaler must not implement Schemer: its JSON form is
// the reflected shape, and a second description could only diverge from it.
type Schemer interface {
	JSONSchema() json.RawMessage
}

const schemerMethod = "JSONSchema"

// hasSchemer reports whether t implements Schemer on its value or pointer.
func hasSchemer(t reflect.Type) bool {
	return reflect.PointerTo(t).Implements(reflect.TypeFor[Schemer]())
}

// callMethod calls a method that takes no argument and returns one value. A
// panic, such as a pointer-receiver method dereferencing a field of the zero
// value, is reported as an error.
func callMethod(m reflect.Value) (out reflect.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panicked on the zero value: %v", r)
		}
	}()
	return m.Call(nil)[0], nil
}

// marshalerSchema returns the schema of t, which has the marshaler m: the one
// its Schemer describes. A type without a Schemer fails.
func marshalerSchema(t reflect.Type, m, path string) (*schema, error) {
	if !hasSchemer(t) {
		reason := "it implements " + m + ", so its JSON form is not its reflected shape: implement " + schemerMethod + "() json.RawMessage on the type to describe it"
		if t.Kind() == reflect.String {
			reason += ", or remove the marshaler; an Enum source (" + enumMethod + ") alone is not enough, since a marshaler can write something other than the enum's strings"
		}
		return nil, fail(t, path, reason)
	}
	out, err := callMethod(reflect.New(t).MethodByName(schemerMethod))
	if err != nil {
		return nil, fail(t, path, schemerMethod+" "+err.Error())
	}
	raw := out.Bytes()
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, fail(t, path, schemerMethod+" returns invalid JSON: "+err.Error())
	}
	if _, ok := tree.(map[string]any); !ok {
		return nil, fail(t, path, schemerMethod+" must return a JSON object")
	}
	if key := foreignKey(tree, false); key != "" {
		return nil, fail(t, path, schemerMethod+" returns a schema with a "+key+" key, which the generator owns")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, fail(t, path, schemerMethod+" returns invalid JSON: "+err.Error())
	}
	return &schema{raw: buf.Bytes()}, nil
}

// foreignKey returns the first $ref or $defs key anywhere in v, or "". The
// members of a properties object are names, so a property called $ref or
// $defs is not a keyword; its value is a schema again.
func foreignKey(v any, names bool) string {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if !names && (k == "$ref" || k == "$defs") {
				return k
			}
			if found := foreignKey(v[k], !names && k == "properties"); found != "" {
				return found
			}
		}
	case []any:
		for _, e := range v {
			if found := foreignKey(e, false); found != "" {
				return found
			}
		}
	}
	return ""
}

// rawMembers splits a compact JSON object into its members, keeping their
// order and each value's bytes.
func rawMembers(raw json.RawMessage) object {
	dec := json.NewDecoder(bytes.NewReader(raw))
	// The raw object was validated when it was taken from the Schemer.
	_, _ = dec.Token()
	var m object
	for dec.More() {
		key, _ := dec.Token()
		var val json.RawMessage
		_ = dec.Decode(&val)
		m = append(m, member{key.(string), literal(val)})
	}
	return m
}
