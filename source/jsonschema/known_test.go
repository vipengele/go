package jsonschema

import (
	"encoding/json"
	"testing"
	"time"
)

// knownCase states what a known-table type is as a field, an element and a
// map value, and a sample that encoding/json writes for it.
type knownCase[T any] struct {
	// plain is the inline schema, and nullable the same schema widened to
	// accept null.
	plain, nullable string
	// omitEmptyRequired reports that omitempty cannot omit the type.
	omitEmptyRequired bool
	sample            T
}

func checkKnown[T any](t *testing.T, c knownCase[T]) {
	t.Helper()
	object := func(props, required string) string {
		s := `{"type":"object","properties":{"V":` + props + `}`
		if required != "" {
			s += `,"required":["V"]`
		}
		return s + `}`
	}
	t.Run("plain", func(t *testing.T) {
		wantSchema[struct{ V T }](t, object(c.plain, "V"))
		conforms(t, struct{ V T }{}, struct{ V T }{c.sample})
	})
	t.Run("pointer", func(t *testing.T) {
		wantSchema[struct{ V *T }](t, object(c.nullable, ""))
		conforms(t, struct{ V *T }{}, struct{ V *T }{&c.sample})
	})
	t.Run("omitempty", func(t *testing.T) {
		required := ""
		if c.omitEmptyRequired {
			required = "V"
		}
		wantSchema[struct {
			V T `json:",omitempty"`
		}](t, object(c.plain, required))
		conforms(t, struct {
			V T `json:",omitempty"`
		}{}, struct {
			V T `json:",omitempty"`
		}{c.sample})
	})
	t.Run("omitempty pointer", func(t *testing.T) {
		wantSchema[struct {
			V *T `json:",omitempty"`
		}](t, object(c.plain, ""))
		conforms(t, struct {
			V *T `json:",omitempty"`
		}{}, struct {
			V *T `json:",omitempty"`
		}{&c.sample})
	})
	t.Run("omitzero", func(t *testing.T) {
		wantSchema[struct {
			V T `json:",omitzero"`
		}](t, object(c.plain, ""))
		conforms(t, struct {
			V T `json:",omitzero"`
		}{}, struct {
			V T `json:",omitzero"`
		}{c.sample})
	})
	t.Run("slice element", func(t *testing.T) {
		wantSchema[[]T](t, `{"type":"array","items":`+c.plain+`}`)
		conforms(t, []T{c.sample}, []T{})
	})
	t.Run("pointer element", func(t *testing.T) {
		wantSchema[[]*T](t, `{"type":"array","items":`+c.nullable+`}`)
		conforms(t, []*T{nil, &c.sample})
	})
	t.Run("map value", func(t *testing.T) {
		wantSchema[map[string]T](t, `{"type":"object","additionalProperties":`+c.plain+`}`)
		conforms(t, map[string]T{"k": c.sample})
	})
}

func TestKnownTime(t *testing.T) {
	checkKnown(t, knownCase[time.Time]{
		plain:             `{"type":"string","format":"date-time"}`,
		nullable:          `{"type":["string","null"],"format":"date-time"}`,
		omitEmptyRequired: true,
		sample:            time.Date(2026, 12, 5, 10, 30, 0, 123, time.UTC),
	})
}

func TestKnownDuration(t *testing.T) {
	checkKnown(t, knownCase[time.Duration]{
		plain:    `{"type":"integer","minimum":-9223372036854775808,"maximum":9223372036854775807}`,
		nullable: `{"type":["integer","null"],"minimum":-9223372036854775808,"maximum":9223372036854775807}`,
		sample:   time.Duration(1<<63 - 1),
	})
}

func TestKnownRawMessage(t *testing.T) {
	checkKnown(t, knownCase[json.RawMessage]{
		plain:    `{}`,
		nullable: `{}`,
		sample:   json.RawMessage(`{"a":[1,"x",null]}`),
	})
}

func TestKnownNumber(t *testing.T) {
	checkKnown(t, knownCase[json.Number]{
		plain:    `{"type":"number"}`,
		nullable: `{"type":["number","null"]}`,
		sample:   json.Number("-12.5e3"),
	})
}

func TestKnownTableMatchesTheExactType(t *testing.T) {
	type myTime time.Time
	type myDuration time.Duration
	type myNumber json.Number
	wantSchema[myTime](t, `{"$ref":"#/$defs/myTime","$defs":{"myTime":{"type":"object"}}}`)
	wantSchema[myDuration](t, `{"$ref":"#/$defs/myDuration","$defs":{"myDuration":{"type":"integer","minimum":-9223372036854775808,"maximum":9223372036854775807}}}`)
	wantSchema[myNumber](t, `{"$ref":"#/$defs/myNumber","$defs":{"myNumber":{"type":"string"}}}`)
}

func TestKnownTypesAsRootsAreInlined(t *testing.T) {
	wantSchema[time.Time](t, `{"type":"string","format":"date-time"}`)
	wantSchema[*time.Time](t, `{"type":"string","format":"date-time"}`)
	wantSchema[json.Number](t, `{"type":"number"}`)
}

func TestKnownTypeAsMapKey(t *testing.T) {
	wantSchema[map[json.Number]int](t, `{"type":"object","additionalProperties":{"type":"integer"}}`)
	wantSchema[map[time.Duration]int](t, `{"type":"object","propertyNames":{"pattern":"^-?(0|[1-9][0-9]*)$"},"additionalProperties":{"type":"integer"}}`)
	conforms(t, map[json.Number]int{"1.5": 1})
	conforms(t, map[time.Duration]int{time.Second: 1})
}
