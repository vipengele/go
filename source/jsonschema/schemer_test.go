package jsonschema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

// schemerPoint marshals as [x,y] and describes it by a schema written with
// whitespace and keys out of alphabetical order.
type schemerPoint struct{ X, Y int }

func (p schemerPoint) MarshalJSON() ([]byte, error) {
	return fmt.Appendf(nil, "[%d,%d]", p.X, p.Y), nil
}

func (schemerPoint) JSONSchema() json.RawMessage {
	return json.RawMessage(`{ "type": "array", "minItems": 2, "maxItems": 2, "items": { "type": "integer" } }`)
}

const schemerPointDef = `"schemerPoint":{"type":"array","minItems":2,"maxItems":2,"items":{"type":"integer"}}`

var (
	_ Schemer = schemerPoint{}
	_ Schemer = (*schemerPointerPoint)(nil)
)

func TestSchemerSchemaIsTheTypesDef(t *testing.T) {
	wantSchema[schemerPoint](t, `{"$ref":"#/$defs/schemerPoint","$defs":{`+schemerPointDef+`}}`)
	wantSchema[struct{ P schemerPoint }](t, `{"type":"object","properties":{"P":{"$ref":"#/$defs/schemerPoint"}},"required":["P"],"$defs":{`+schemerPointDef+`}}`)
}

func TestSchemerPointerIsNullable(t *testing.T) {
	wantSchema[struct{ P *schemerPoint }](t, `{"type":"object","properties":{"P":{"anyOf":[{"$ref":"#/$defs/schemerPoint"},{"type":"null"}]}},"$defs":{`+schemerPointDef+`}}`)
}

func TestSchemerPromotedToAnUnnamedStructIsNullableBehindAPointer(t *testing.T) {
	const point = `{"type":"array","minItems":2,"maxItems":2,"items":{"type":"integer"}}`
	const nullable = `"anyOf":[` + point + `,{"type":"null"}]`
	wantSchema[struct{ P struct{ schemerPoint } }](t, `{"type":"object","properties":{"P":`+point+`},"required":["P"]}`)
	wantSchema[struct {
		P *struct{ schemerPoint } `description:"d"`
	}](t, `{"type":"object","properties":{"P":{"description":"d",`+nullable+`}}}`)
	wantSchema[[]*struct{ schemerPoint }](t, `{"type":"array","items":{`+nullable+`}}`)
	wantSchema[map[string]*struct{ schemerPoint }](t, `{"type":"object","additionalProperties":{`+nullable+`}}`)
}

func TestSchemerConformance(t *testing.T) {
	p := schemerPoint{1, 2}
	conforms(t, schemerPoint{}, p)
	conforms(t, struct {
		P  schemerPoint
		Q  *schemerPoint
		L  []schemerPoint
		M  map[string]schemerPoint
		OE schemerPoint `json:",omitempty"`
	}{P: p, Q: &p, L: []schemerPoint{p}, M: map[string]schemerPoint{"k": p}})
}

// schemerPointerPoint has a marshaler and a schema on its pointer.
type schemerPointerPoint struct{ N int }

func (p *schemerPointerPoint) MarshalJSON() ([]byte, error) {
	return fmt.Appendf(nil, `"p%d"`, p.N), nil
}

func (*schemerPointerPoint) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"string","pattern":"^p[0-9]+$"}`)
}

func TestSchemerOnAPointerReceiver(t *testing.T) {
	wantSchema[struct{ P schemerPointerPoint }](t, `{"type":"object","properties":{"P":{"$ref":"#/$defs/schemerPointerPoint"}},"required":["P"],"$defs":{"schemerPointerPoint":{"type":"string","pattern":"^p[0-9]+$"}}}`)
	conforms(t, struct{ P *schemerPointerPoint }{&schemerPointerPoint{7}})
}

// schemerText has a TextMarshaler and no JSONSchema.
type schemerText string

func (schemerText) MarshalText() ([]byte, error) { return []byte("x"), nil }

// schemerList is a slice with a marshaler, which writes it even when it is nil.
type schemerList []int

func (schemerList) MarshalJSON() ([]byte, error) { return []byte(`"list"`), nil }

func (schemerList) JSONSchema() json.RawMessage { return json.RawMessage(`{"const":"list"}`) }

func TestSchemerSliceWithMarshalerIsNeverNull(t *testing.T) {
	wantSchema[struct{ L schemerList }](t, `{"type":"object","properties":{"L":{"$ref":"#/$defs/schemerList"}},"required":["L"],"$defs":{"schemerList":{"const":"list"}}}`)
	wantSchema[[]schemerList](t, `{"type":"array","items":{"$ref":"#/$defs/schemerList"},"$defs":{"schemerList":{"const":"list"}}}`)
}

func TestMarshalerWithoutSchemerFails(t *testing.T) {
	t.Run("a struct", func(t *testing.T) {
		wantError[struct{ P marshalsOnValue }](t, reflect.TypeFor[marshalsOnValue](), "P", "implement JSONSchema() json.RawMessage")
	})
	t.Run("a string-kind type says an Enum source is not enough", func(t *testing.T) {
		wantError[struct{ P schemerText }](t, reflect.TypeFor[schemerText](), "P", "alone is not enough")
		wantError[struct{ P schemerText }](t, reflect.TypeFor[schemerText](), "P", "JSONSchema()")
	})
}

// schemerBad returns whatever its schema field holds.
type schemerBad struct{ schema string }

func (schemerBad) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

func (b schemerBad) JSONSchema() json.RawMessage { return json.RawMessage(b.schema) }

type schemerInvalid struct{ schemerBad }

func (schemerInvalid) JSONSchema() json.RawMessage { return json.RawMessage(`{"type":`) }

type schemerArray struct{ schemerBad }

func (schemerArray) JSONSchema() json.RawMessage { return json.RawMessage(`[{"type":"string"}]`) }

type schemerNull struct{ schemerBad }

func (schemerNull) JSONSchema() json.RawMessage { return json.RawMessage(`null`) }

type schemerEmpty struct{ schemerBad }

func (schemerEmpty) JSONSchema() json.RawMessage { return nil }

type schemerNestedRef struct{ schemerBad }

func (schemerNestedRef) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"a":{"items":{"$ref":"#/$defs/x"}}}}`)
}

type schemerRootDefs struct{ schemerBad }

func (schemerRootDefs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"$defs":{"x":{}}}`)
}

type schemerRefInArray struct{ schemerBad }

func (schemerRefInArray) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"anyOf":[{"type":"null"},{"$ref":"#/x"}]}`)
}

type schemerPropertyHoldingRef struct{ schemerBad }

func (schemerPropertyHoldingRef) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"properties":{"properties":{"$ref":"#/x"}}}`)
}

type schemerRefProperty struct{ schemerBad }

func (schemerRefProperty) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"$ref":{"type":"string"},"$defs":{"properties":{"$ref":{}}}}}`)
}

type schemerPanics struct{ schemerBad }

func (s schemerPanics) JSONSchema() json.RawMessage { return json.RawMessage((*[1]string)(nil)[0]) }

func TestSchemerResultIsChecked(t *testing.T) {
	t.Run("invalid JSON", func(t *testing.T) {
		wantError[struct{ V schemerInvalid }](t, reflect.TypeFor[schemerInvalid](), "V", "invalid JSON")
		wantError[struct{ V schemerEmpty }](t, reflect.TypeFor[schemerEmpty](), "V", "invalid JSON")
	})
	t.Run("not an object", func(t *testing.T) {
		wantError[struct{ V schemerArray }](t, reflect.TypeFor[schemerArray](), "V", "JSON object")
		wantError[struct{ V schemerNull }](t, reflect.TypeFor[schemerNull](), "V", "JSON object")
	})
	t.Run("a nested $ref", func(t *testing.T) {
		wantError[struct{ V schemerNestedRef }](t, reflect.TypeFor[schemerNestedRef](), "V", "$ref")
		wantError[struct{ V schemerRefInArray }](t, reflect.TypeFor[schemerRefInArray](), "V", "$ref")
	})
	t.Run("$defs", func(t *testing.T) {
		wantError[struct{ V schemerRootDefs }](t, reflect.TypeFor[schemerRootDefs](), "V", "$defs")
	})
	t.Run("a $ref inside a property called properties", func(t *testing.T) {
		wantError[struct{ V schemerPropertyHoldingRef }](t, reflect.TypeFor[schemerPropertyHoldingRef](), "V", "$ref")
	})
	t.Run("a panic", func(t *testing.T) {
		wantError[struct{ V schemerPanics }](t, reflect.TypeFor[schemerPanics](), "V", "panicked")
	})
}

func TestSchemerPropertyNamedRefIsAllowed(t *testing.T) {
	wantSchema[schemerRefProperty](t, `{"$ref":"#/$defs/schemerRefProperty","$defs":{"schemerRefProperty":{"type":"object","properties":{"$ref":{"type":"string"},"$defs":{"properties":{"$ref":{}}}}}}}`)
}

// schemerNoMarshaler has JSONSchema and no marshaler.
type schemerNoMarshaler struct{ A string }

func (schemerNoMarshaler) JSONSchema() json.RawMessage { return json.RawMessage(`{}`) }

type schemerPointerNoMarshaler struct{ A string }

func (*schemerPointerNoMarshaler) JSONSchema() json.RawMessage { return json.RawMessage(`{}`) }

func TestSchemerWithoutMarshalerFails(t *testing.T) {
	wantError[struct{ V schemerNoMarshaler }](t, reflect.TypeFor[schemerNoMarshaler](), "V", "no json.Marshaler")
	wantError[struct{ V *schemerNoMarshaler }](t, reflect.TypeFor[schemerNoMarshaler](), "V", "no json.Marshaler")
	wantError[struct{ V schemerPointerNoMarshaler }](t, reflect.TypeFor[schemerPointerNoMarshaler](), "V", "no json.Marshaler")
	wantError[schemerNoMarshaler](t, reflect.TypeFor[schemerNoMarshaler](), "schemerNoMarshaler", "diverge")
}

// schemerOrdered has keys that are not alphabetical, nested and in arrays.
type schemerOrdered struct{}

func (schemerOrdered) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }

func (schemerOrdered) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"title":"Z <&>","type":"object","required":["b","a"],"properties":{"b":{"type":"string","enum":["z","a"]},"a":{"type":"integer","minimum":0}},"description":"\u003c\u00e9 \u2028 é"}`)
}

func TestSchemerIsReindentedInItsOwnKeyOrder(t *testing.T) {
	got, err := For[schemerOrdered]()
	if err != nil {
		t.Fatal(err)
	}
	const want = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$ref": "#/$defs/schemerOrdered",
  "$defs": {
    "schemerOrdered": {
      "title": "Z <&>",
      "type": "object",
      "required": [
        "b",
        "a"
      ],
      "properties": {
        "b": {
          "type": "string",
          "enum": [
            "z",
            "a"
          ]
        },
        "a": {
          "type": "integer",
          "minimum": 0
        }
      },
      "description": "\u003c\u00e9 \u2028 é"
    }
  }
}
`
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	again, err := For[schemerOrdered]()
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(got) {
		t.Fatal("the bytes differ between calls")
	}
}

func TestSchemerPromotedFromAnEmbeddedTypeDescribesAnUnnamedStruct(t *testing.T) {
	wantSchema[struct{ schemerPoint }](t, `{"type":"array","minItems":2,"maxItems":2,"items":{"type":"integer"}}`)
	conforms(t, struct{ schemerPoint }{schemerPoint{3, 4}})
}
