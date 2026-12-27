package jsonschema

import (
	"reflect"
	"testing"
	"unsafe"
)

func TestScalarKinds(t *testing.T) {
	wantSchema[bool](t, `{"type":"boolean"}`)
	wantSchema[string](t, `{"type":"string"}`)
	wantSchema[float32](t, `{"type":"number"}`)
	wantSchema[float64](t, `{"type":"number"}`)
}

func TestIntegerRanges(t *testing.T) {
	wantSchema[int](t, `{"type":"integer"}`)
	wantSchema[int8](t, `{"type":"integer","minimum":-128,"maximum":127}`)
	wantSchema[int16](t, `{"type":"integer","minimum":-32768,"maximum":32767}`)
	wantSchema[int32](t, `{"type":"integer","minimum":-2147483648,"maximum":2147483647}`)
	wantSchema[int64](t, `{"type":"integer","minimum":-9223372036854775808,"maximum":9223372036854775807}`)
	wantSchema[uint](t, `{"type":"integer","minimum":0}`)
	wantSchema[uintptr](t, `{"type":"integer","minimum":0}`)
	wantSchema[uint8](t, `{"type":"integer","minimum":0,"maximum":255}`)
	wantSchema[uint16](t, `{"type":"integer","minimum":0,"maximum":65535}`)
	wantSchema[uint32](t, `{"type":"integer","minimum":0,"maximum":4294967295}`)
	wantSchema[uint64](t, `{"type":"integer","minimum":0,"maximum":18446744073709551615}`)
}

type namedInt int8

type namedFloat float64

func TestDefinedScalarsAreDefs(t *testing.T) {
	wantSchema[namedInt](t, `{"$ref":"#/$defs/namedInt","$defs":{"namedInt":{"type":"integer","minimum":-128,"maximum":127}}}`)
	wantSchema[namedFloat](t, `{"$ref":"#/$defs/namedFloat","$defs":{"namedFloat":{"type":"number"}}}`)
}

type myByte byte

type blob []byte

func TestByteSlices(t *testing.T) {
	wantSchema[[]byte](t, `{"type":"string","contentEncoding":"base64"}`)
	wantSchema[[]myByte](t, `{"type":"string","contentEncoding":"base64"}`)
	wantSchema[blob](t, `{"$ref":"#/$defs/blob","$defs":{"blob":{"type":"string","contentEncoding":"base64"}}}`)
	wantSchema[[2]byte](t, `{"type":"array","items":{"type":"integer","minimum":0,"maximum":255},"minItems":2,"maxItems":2}`)
}

func TestArraysAndSlices(t *testing.T) {
	wantSchema[[3]string](t, `{"type":"array","items":{"type":"string"},"minItems":3,"maxItems":3}`)
	wantSchema[[]int](t, `{"type":"array","items":{"type":"integer"}}`)
	wantSchema[[][]string](t, `{"type":"array","items":{"type":["array","null"],"items":{"type":"string"}}}`)
	wantSchema[[]*string](t, `{"type":"array","items":{"type":["string","null"]}}`)
	wantSchema[[]any](t, `{"type":"array","items":{}}`)
}

type strKey string

func TestMaps(t *testing.T) {
	wantSchema[map[string]int](t, `{"type":"object","additionalProperties":{"type":"integer"}}`)
	wantSchema[map[strKey]int](t, `{"type":"object","propertyNames":{"$ref":"#/$defs/strKey"},"additionalProperties":{"type":"integer"},"$defs":{"strKey":{"type":"string"}}}`)
	wantSchema[map[int]string](t, `{"type":"object","propertyNames":{"pattern":"^-?(0|[1-9][0-9]*)$"},"additionalProperties":{"type":"string"}}`)
	wantSchema[map[uint16]string](t, `{"type":"object","propertyNames":{"pattern":"^(0|[1-9][0-9]*)$"},"additionalProperties":{"type":"string"}}`)
	wantSchema[map[namedInt]bool](t, `{"type":"object","propertyNames":{"pattern":"^-?(0|[1-9][0-9]*)$"},"additionalProperties":{"type":"boolean"}}`)
	wantSchema[map[string]any](t, `{"type":"object","additionalProperties":{}}`)
}

func TestNullAtEveryPosition(t *testing.T) {
	wantSchema[map[string]*string](t, `{"type":"object","additionalProperties":{"type":["string","null"]}}`)
	wantSchema[map[string][]int](t, `{"type":"object","additionalProperties":{"type":["array","null"],"items":{"type":"integer"}}}`)
	wantSchema[map[string]map[string]int](t, `{"type":"object","additionalProperties":{"type":["object","null"],"additionalProperties":{"type":"integer"}}}`)
	wantSchema[[]*rootStruct](t, `{"type":"array","items":{"anyOf":[{"$ref":"#/$defs/rootStruct"},{"type":"null"}]},"$defs":{"rootStruct":{"type":"object","properties":{"A":{"type":"string"}},"required":["A"]}}}`)
	wantSchema[map[string]*rootStruct](t, `{"type":"object","additionalProperties":{"anyOf":[{"$ref":"#/$defs/rootStruct"},{"type":"null"}]},"$defs":{"rootStruct":{"type":"object","properties":{"A":{"type":"string"}},"required":["A"]}}}`)
	wantSchema[[]rootNamedSlice](t, `{"type":"array","items":{"anyOf":[{"$ref":"#/$defs/rootNamedSlice"},{"type":"null"}]},"$defs":{"rootNamedSlice":{"type":"array","items":{"$ref":"#/$defs/rootStruct"}},"rootStruct":{"type":"object","properties":{"A":{"type":"string"}},"required":["A"]}}}`)
	wantSchema[[]blob](t, `{"type":"array","items":{"anyOf":[{"$ref":"#/$defs/blob"},{"type":"null"}]},"$defs":{"blob":{"type":"string","contentEncoding":"base64"}}}`)
	wantSchema[[][]byte](t, `{"type":"array","items":{"type":["string","null"],"contentEncoding":"base64"}}`)
}

func TestEmptyStruct(t *testing.T) {
	wantSchema[struct{}](t, `{"type":"object"}`)
}

type marshalsOnValue struct{}

func (marshalsOnValue) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

type marshalsOnPointer struct{}

func (*marshalsOnPointer) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

type textOnValue struct{}

func (textOnValue) MarshalText() ([]byte, error) { return []byte("x"), nil }

type textOnPointer struct{}

func (*textOnPointer) MarshalText() ([]byte, error) { return []byte("x"), nil }

func TestRefusals(t *testing.T) {
	t.Run("json.Marshaler on the value", func(t *testing.T) {
		wantError[marshalsOnValue](t, reflect.TypeFor[marshalsOnValue](), "marshalsOnValue", "json.Marshaler")
	})
	t.Run("json.Marshaler on the pointer", func(t *testing.T) {
		wantError[marshalsOnPointer](t, reflect.TypeFor[marshalsOnPointer](), "marshalsOnPointer", "json.Marshaler")
	})
	t.Run("encoding.TextMarshaler on the value", func(t *testing.T) {
		wantError[textOnValue](t, reflect.TypeFor[textOnValue](), "textOnValue", "encoding.TextMarshaler")
	})
	t.Run("encoding.TextMarshaler on the pointer", func(t *testing.T) {
		wantError[textOnPointer](t, reflect.TypeFor[textOnPointer](), "textOnPointer", "encoding.TextMarshaler")
	})
	t.Run("a marshaler in a field", func(t *testing.T) {
		wantError[struct{ At marshalsOnValue }](t, reflect.TypeFor[marshalsOnValue](), "At", "json.Marshaler")
	})
	t.Run("a channel", func(t *testing.T) {
		wantError[struct{ C chan int }](t, reflect.TypeFor[chan int](), "C", "channel")
	})
	t.Run("a function", func(t *testing.T) {
		wantError[struct{ F func() }](t, reflect.TypeFor[func()](), "F", "function")
	})
	t.Run("a complex number", func(t *testing.T) {
		wantError[struct{ C complex128 }](t, reflect.TypeFor[complex128](), "C", "complex")
	})
	t.Run("unsafe.Pointer", func(t *testing.T) {
		wantError[struct{ P unsafe.Pointer }](t, reflect.TypeFor[unsafe.Pointer](), "P", "unsafe.Pointer")
	})
	t.Run("a non-empty interface", func(t *testing.T) {
		wantError[struct{ E error }](t, reflect.TypeFor[error](), "E", "non-empty interface")
	})
	t.Run("a map key that is not a string or integer", func(t *testing.T) {
		wantError[struct{ M map[float64]int }](t, reflect.TypeFor[map[float64]int](), "M", "neither a string nor an integer")
	})
	t.Run("an integer map key with a TextMarshaler", func(t *testing.T) {
		wantError[map[intKeyText]int](t, reflect.TypeFor[map[intKeyText]int](), "", "encoding.TextMarshaler")
	})
	t.Run("a string map key with a marshaler", func(t *testing.T) {
		wantError[map[strKeyText]int](t, reflect.TypeFor[map[strKeyText]int](), "", "encoding.TextMarshaler")
	})
}

type intKeyText int

func (intKeyText) MarshalText() ([]byte, error) { return []byte("k"), nil }

type strKeyText string

func (strKeyText) MarshalText() ([]byte, error) { return []byte("k"), nil }

func TestErrorPathsFollowTheGoFieldPath(t *testing.T) {
	type deep struct{ C chan int }
	t.Run("a field", func(t *testing.T) {
		wantError[ledgerWithChan](t, reflect.TypeFor[chan int](), "ledgerWithChan.Entries[].C", "channel")
	})
	t.Run("a map value", func(t *testing.T) {
		wantError[map[string]deep](t, reflect.TypeFor[chan int](), "{}.C", "channel")
	})
	t.Run("an element of an unnamed root", func(t *testing.T) {
		wantError[[]func()](t, reflect.TypeFor[func()](), "[]", "function")
	})
	t.Run("the first error in declaration order", func(t *testing.T) {
		wantError[struct {
			A chan int
			B func()
		}](t, reflect.TypeFor[chan int](), "A", "channel")
	})
	t.Run("a field promoted from an embedded struct", func(t *testing.T) {
		wantError[outerEmbedding](t, reflect.TypeFor[chan int](), "outerEmbedding.innerEmbedded.C", "channel")
	})
}

type ledgerEntry struct{ C chan int }

type ledgerWithChan struct{ Entries []ledgerEntry }

type innerEmbedded struct{ C chan int }

type outerEmbedding struct{ innerEmbedded }

func TestMapKeyPatternsFollowTheSignOfTheKey(t *testing.T) {
	const signed = `{"type":"object","propertyNames":{"pattern":"^-?(0|[1-9][0-9]*)$"},"additionalProperties":{"type":"string"}}`
	const unsigned = `{"type":"object","propertyNames":{"pattern":"^(0|[1-9][0-9]*)$"},"additionalProperties":{"type":"string"}}`
	wantSchema[map[int]string](t, signed)
	wantSchema[map[int8]string](t, signed)
	wantSchema[map[int64]string](t, signed)
	wantSchema[map[uint]string](t, unsigned)
	wantSchema[map[uint8]string](t, unsigned)
	wantSchema[map[uint64]string](t, unsigned)
	wantSchema[map[uintptr]string](t, unsigned)
}

func TestIsIntegerCoversEveryIntegerKind(t *testing.T) {
	for _, k := range []reflect.Kind{
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
	} {
		if !isInteger(k) {
			t.Errorf("isInteger(%s) = false", k)
		}
	}
	for _, k := range []reflect.Kind{reflect.Bool, reflect.Float32, reflect.Float64, reflect.Complex64, reflect.String, reflect.UnsafePointer} {
		if isInteger(k) {
			t.Errorf("isInteger(%s) = true", k)
		}
	}
}

func TestNullUnderOmitOptions(t *testing.T) {
	const (
		array    = `{"type":"array","items":{"type":"integer"}}`
		nullable = `{"type":["array","null"],"items":{"type":"integer"}}`
	)
	field := func(schema string) string { return `{"type":"object","properties":{"F":` + schema + `}}` }
	wantSchema[struct {
		F *[]int `json:",omitempty"`
	}](t, field(nullable))
	wantSchema[struct {
		F *[]int `json:",omitzero"`
	}](t, field(nullable))
	wantSchema[struct {
		F *map[string]int `json:",omitempty"`
	}](t, field(`{"type":["object","null"],"additionalProperties":{"type":"integer"}}`))
	wantSchema[struct {
		F **int `json:",omitempty,omitzero"`
	}](t, field(`{"type":["integer","null"]}`))
	wantSchema[struct {
		F *int `json:",omitzero"`
	}](t, field(`{"type":"integer"}`))

	const ref = `{"$ref":"#/$defs/zeroSlice"}`
	zero := func(schema string) string {
		return `{"type":"object","properties":{"F":` + schema + `},"$defs":{"zeroSlice":` + array + `}}`
	}
	wantSchema[struct {
		F zeroSlice `json:",omitzero"`
	}](t, zero(`{"anyOf":[`+ref+`,{"type":"null"}]}`))
	wantSchema[struct {
		F zeroSlice `json:",omitempty"`
	}](t, zero(ref))
	wantSchema[struct {
		F zeroSlice `json:",omitempty,omitzero"`
	}](t, zero(ref))
}
