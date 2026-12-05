package jsonschema

import (
	"encoding"
	"reflect"
	"strings"
	"testing"
)

type enumLevel string

func (enumLevel) JSONSchemaEnum() []enumLevel { return []enumLevel{"low", "high", "critical"} }

var _ Enum[enumLevel] = enumLevel("")

const enumLevelDef = `"enumLevel":{"type":"string","enum":["low","high","critical"]}`

func TestEnumIsADefListingItsValuesInOrder(t *testing.T) {
	wantSchema[enumLevel](t, `{"$ref":"#/$defs/enumLevel","$defs":{`+enumLevelDef+`}}`)
}

func TestEnumIsInheritedByEveryField(t *testing.T) {
	wantSchema[struct {
		A enumLevel
		B enumLevel
	}](t, `{"type":"object","properties":{"A":{"$ref":"#/$defs/enumLevel"},"B":{"$ref":"#/$defs/enumLevel"}},"required":["A","B"],"$defs":{`+enumLevelDef+`}}`)
}

func TestEnumPointerIsNullable(t *testing.T) {
	wantSchema[struct{ P *enumLevel }](t, `{"type":"object","properties":{"P":{"anyOf":[{"$ref":"#/$defs/enumLevel"},{"type":"null"}]}},"$defs":{`+enumLevelDef+`}}`)
	wantSchema[[]*enumLevel](t, `{"type":"array","items":{"anyOf":[{"$ref":"#/$defs/enumLevel"},{"type":"null"}]},"$defs":{`+enumLevelDef+`}}`)
}

func TestEnumMapKeyInheritsTheValues(t *testing.T) {
	wantSchema[map[enumLevel]int](t, `{"type":"object","propertyNames":{"$ref":"#/$defs/enumLevel"},"additionalProperties":{"type":"integer"},"$defs":{`+enumLevelDef+`}}`)
	conforms(t, map[enumLevel]int{"low": 1, "critical": 2})
}

type enumHolder struct {
	Required enumLevel
	Optional enumLevel  `json:",omitempty"`
	Pointer  *enumLevel `json:"pointer"`
	List     []enumLevel
	ByLevel  map[enumLevel][]enumLevel
}

func TestEnumConformance(t *testing.T) {
	high := enumLevel("high")
	conforms(t,
		enumHolder{Required: "low"},
		enumHolder{Required: "critical", Optional: "high", Pointer: &high, List: []enumLevel{"low"}, ByLevel: map[enumLevel][]enumLevel{"low": {"high"}, "high": nil}},
	)
}

func TestEnumRequiredZeroValueIsNotAllowed(t *testing.T) {
	schema, err := For[enumHolder]()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"Required":"","List":null,"ByLevel":null,"pointer":null}`, `{"Required":"nope","List":null,"ByLevel":null,"pointer":null}`, `{"Required":"low","List":["x"],"ByLevel":null,"pointer":null}`} {
		if err := validate(schema, []byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

type enumNamedKind string

func (enumNamedKind) JSONSchemaEnum() []enumNamedKind { return []enumNamedKind{"a"} }

type enumMarshaled string

func (enumMarshaled) JSONSchemaEnum() []enumMarshaled { return []enumMarshaled{"a", "b"} }

func (enumMarshaled) MarshalText() ([]byte, error) { return []byte("x"), nil }

var _ encoding.TextMarshaler = enumMarshaled("")

type enumEmpty string

func (enumEmpty) JSONSchemaEnum() []enumEmpty { return nil }

type enumDuplicate string

func (enumDuplicate) JSONSchemaEnum() []enumDuplicate { return []enumDuplicate{"a", "b", "a"} }

type enumWrongSignature string

func (enumWrongSignature) JSONSchemaEnum() []string { return []string{"a"} }

type enumWithArgument string

func (enumWithArgument) JSONSchemaEnum(int) []enumWithArgument { return []enumWithArgument{"a"} }

type enumNotString int

func (enumNotString) JSONSchemaEnum() []enumNotString { return []enumNotString{1} }

type enumPointerReceiver string

func (*enumPointerReceiver) JSONSchemaEnum() []enumPointerReceiver { return []enumPointerReceiver{"a"} }

type enumPanics string

func (e enumPanics) JSONSchemaEnum() []enumPanics { return []enumPanics{e[:1]} }

func TestEnumRefusals(t *testing.T) {
	t.Run("a marshaler names both remedies", func(t *testing.T) {
		wantError[struct{ K enumMarshaled }](t, reflect.TypeFor[enumMarshaled](), "K", "JSONSchema()")
		wantError[struct{ K enumMarshaled }](t, reflect.TypeFor[enumMarshaled](), "K", "remove the marshaler")
		wantError[struct{ K enumMarshaled }](t, reflect.TypeFor[enumMarshaled](), "K", "alone is not enough")
	})
	t.Run("an empty list", func(t *testing.T) {
		wantError[struct{ K enumEmpty }](t, reflect.TypeFor[enumEmpty](), "K", "returns no values")
	})
	t.Run("a duplicate", func(t *testing.T) {
		wantError[struct{ K enumDuplicate }](t, reflect.TypeFor[enumDuplicate](), "K", `"a" more than once`)
	})
	t.Run("a method that is not func() []T", func(t *testing.T) {
		wantError[struct{ K enumWrongSignature }](t, reflect.TypeFor[enumWrongSignature](), "K", "signature func() []jsonschema.enumWrongSignature")
		wantError[struct{ K enumWithArgument }](t, reflect.TypeFor[enumWithArgument](), "K", "signature")
	})
	t.Run("a type that is not of string kind", func(t *testing.T) {
		wantError[struct{ K enumNotString }](t, reflect.TypeFor[enumNotString](), "K", "not of string kind")
	})
	t.Run("a pointer receiver", func(t *testing.T) {
		wantError[struct{ K enumPointerReceiver }](t, reflect.TypeFor[enumPointerReceiver](), "K", "pointer receiver")
		wantError[struct{ K *enumPointerReceiver }](t, reflect.TypeFor[enumPointerReceiver](), "K", "pointer receiver")
	})
	t.Run("a method that panics on the zero value", func(t *testing.T) {
		wantError[struct{ K enumPanics }](t, reflect.TypeFor[enumPanics](), "K", "panicked")
	})
	t.Run("a map key", func(t *testing.T) {
		wantError[map[enumEmpty]int](t, reflect.TypeFor[enumEmpty](), "", "returns no values")
		wantError[map[enumMarshaled]int](t, reflect.TypeFor[map[enumMarshaled]int](), "", "encoding.TextMarshaler")
	})
}

func TestEnumDefIsNotRepeatedForEveryUse(t *testing.T) {
	b, err := For[struct {
		A enumNamedKind
		B []enumNamedKind
	}]()
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"enum"`); n != 1 {
		t.Fatalf("enum appears %d times:\n%s", n, b)
	}
}
