package jsonschema

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"
)

// conforms marshals each value with encoding/json and checks the result
// against the schema generated for T.
func conforms[T any](t *testing.T, values ...T) {
	t.Helper()
	schema, err := For[T]()
	if err != nil {
		t.Fatalf("For[%s]: %v", reflect.TypeFor[T](), err)
	}
	for i, v := range values {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("value %d: %v", i, err)
		}
		if err := validate(schema, raw); err != nil {
			t.Errorf("value %d: %s\n%v\nschema:\n%s", i, raw, err, schema)
		}
	}
}

type conformInts struct {
	I   int
	I8  int8
	I16 int16
	I32 int32
	I64 int64
	U   uint
	U8  uint8
	U16 uint16
	U32 uint32
	U64 uint64
	UP  uintptr
}

func TestConformanceOfSizedIntegerLimits(t *testing.T) {
	conforms(t,
		conformInts{},
		conformInts{math.MinInt64, math.MinInt8, math.MinInt16, math.MinInt32, math.MinInt64, 0, 0, 0, 0, 0, 0},
		conformInts{math.MaxInt64, math.MaxInt8, math.MaxInt16, math.MaxInt32, math.MaxInt64, math.MaxUint64, math.MaxUint8, math.MaxUint16, math.MaxUint32, math.MaxUint64, math.MaxUint64},
	)
}

type conformScalars struct {
	B     bool
	S     string
	F32   float32
	F64   float64
	Any   any
	Bytes []byte
	Arr   [3]string
	Raw   [2]byte
	Named namedInt
	Float namedFloat
	Blob  blob
	Mine  []myByte
	HTML  string
}

func TestConformanceOfScalars(t *testing.T) {
	conforms(t,
		conformScalars{},
		conformScalars{B: true, S: "<a&b>", F32: 1.5, F64: 1e21, Any: map[string]any{"k": []any{1, "x", nil}},
			Bytes: []byte("hi"), Arr: [3]string{"a", "b", "c"}, Raw: [2]byte{0, 255}, Named: -128, Float: -0.25,
			Blob: blob("x"), Mine: []myByte{1, 2}, HTML: "</script>"},
		conformScalars{Any: 3.5},
		conformScalars{Any: "text"},
	)
}

type conformContainers struct {
	Ptr      *string
	PtrOmit  *string `json:",omitempty"`
	Slice    []int
	SliceOE  []int `json:",omitempty"`
	SliceOZ  []int `json:",omitzero"`
	Map      map[string]int
	MapOE    map[string]int `json:",omitempty"`
	MapOZ    map[string]int `json:",omitzero"`
	Elems    []*rootStruct
	Values   map[string]*rootStruct
	Rows     [][]string
	Lists    map[string][]int
	Nested   map[string]map[string]int
	IntKeys  map[int]string
	UintKeys map[uint8]string
	NamedKey map[strKey]bool
	Named    rootNamedSlice
	Struct   rootStruct `json:",omitempty"`
	Arr      [2]int     `json:",omitempty"`
	StructOZ rootStruct `json:",omitzero"`
}

func TestConformanceOfContainers(t *testing.T) {
	s := "x"
	populated := conformContainers{
		Ptr: &s, PtrOmit: &s,
		Slice: []int{1}, SliceOE: []int{1}, SliceOZ: []int{},
		Map: map[string]int{"a": 1}, MapOE: map[string]int{"a": 1}, MapOZ: map[string]int{},
		Elems:    []*rootStruct{nil, {A: "a"}},
		Values:   map[string]*rootStruct{"nil": nil, "set": {A: "a"}},
		Rows:     [][]string{nil, {"a"}},
		Lists:    map[string][]int{"nil": nil, "set": {1}},
		Nested:   map[string]map[string]int{"nil": nil, "set": {"a": 1}},
		IntKeys:  map[int]string{-5: "a", 0: "b", math.MaxInt64: "c", math.MinInt64: "d"},
		UintKeys: map[uint8]string{0: "a", 255: "b"},
		NamedKey: map[strKey]bool{"k": true},
		Named:    rootNamedSlice{{A: "a"}},
		Struct:   rootStruct{A: "a"},
		Arr:      [2]int{1, 2},
		StructOZ: rootStruct{A: "a"},
	}
	conforms(t, conformContainers{}, populated)
}

// conformMarshalers holds the known-table types, an Enum source and a Schemer
// type, each as the kinds of position a field can take.
type conformMarshalers struct {
	At       time.Time
	AtPtr    *time.Time
	AtOmit   time.Time `json:",omitempty"`
	AtZero   time.Time `json:",omitzero"`
	Timeout  time.Duration
	Raw      json.RawMessage
	RawOmit  json.RawMessage `json:",omitempty"`
	Count    json.Number
	CountPtr *json.Number
	Level    enumLevel
	Levels   []enumLevel
	ByLevel  map[enumLevel]time.Duration
	Point    schemerPoint
	Points   []schemerPoint
	PointPtr *schemerPoint
	Times    map[string]time.Time
}

func TestConformanceOfMarshalers(t *testing.T) {
	at := time.Date(2026, 12, 5, 10, 0, 0, 5, time.UTC)
	n := json.Number("3")
	p := schemerPoint{1, 2}
	conforms(t,
		conformMarshalers{Level: "low"},
		conformMarshalers{
			At: at, AtPtr: &at, AtOmit: at, AtZero: at, Timeout: math.MinInt64,
			Raw: json.RawMessage(`[1,{"a":null}]`), RawOmit: json.RawMessage(`"x"`),
			Count: "-1.5e2", CountPtr: &n, Level: "critical", Levels: []enumLevel{"high"},
			ByLevel: map[enumLevel]time.Duration{"low": time.Second}, Point: p, Points: []schemerPoint{p}, PointPtr: &p,
			Times: map[string]time.Time{"a": at},
		},
	)
}

func TestConformanceOfEmbedding(t *testing.T) {
	conforms(t, embeddedPtrOwner{}, embeddedPtrOwner{embeddedBase: &embeddedBase{ID: 1, Name: "n"}, Own: "o"})
	conforms(t, embeddedValueOwner{}, embeddedValueOwner{embeddedBase{1, "n"}, "o"})
	conforms(t, embeddedNamed{})
	conforms(t, embeddedShadow{})
	conforms(t, embeddedTaggedBeatsUntagged{})
	conforms(t, embeddedTie{})
	conforms(t, embeddedDeep{})
}

func TestConformanceOfEmbeddedPointerWithNullableFields(t *testing.T) {
	type inner struct {
		P *int
		S []int
		M map[string]int
	}
	type outer struct{ *inner }
	one := 1
	conforms(t, outer{}, outer{&inner{}}, outer{&inner{P: &one, S: []int{1}, M: map[string]int{"a": 1}}})
}

func TestConformanceOfRecursion(t *testing.T) {
	leaf := nodeTree{}
	conforms(t, nodeTree{}, nodeTree{Children: []nodeTree{leaf, {Next: &leaf}}, Next: &leaf})
	conforms(t, pingNode{}, pingNode{Pong: &pongNode{Ping: []pingNode{{}}}})
}

func TestConformanceOfGenerics(t *testing.T) {
	conforms(t, Page[Item]{}, Page[Item]{Items: []Item{{ID: 1}}})
	conforms(t, Pair[string, Page[Item]]{Key: "k"})
}

func TestConformanceOfRoots(t *testing.T) {
	conforms[*rootStruct](t, &rootStruct{A: "a"})
	conforms(t, []rootStruct{{A: "a"}}, []rootStruct{})
	conforms(t, map[string]int{"a": 1}, map[string]int{})
	conforms(t, int8(-128), int8(127))
	conforms[any](t, nil, 1, "x")
}

func TestConformanceCatchesAWrongSchema(t *testing.T) {
	schema, err := For[rootStruct]()
	if err != nil {
		t.Fatal(err)
	}
	if err := validate(schema, []byte(`{"A":1}`)); err == nil {
		t.Fatal("a number was accepted for a string field")
	}
	if err := validate(schema, []byte(`{}`)); err == nil {
		t.Fatal("a missing required field was accepted")
	}
}

// zeroSlice and zeroMap answer omitzero themselves, one on the value and one
// on the pointer, and never call a value zero, so a nil one is written.
type zeroSlice []int

func (zeroSlice) IsZero() bool { return false }

type zeroMap map[string]int

func (*zeroMap) IsZero() bool { return false }

func TestConformanceOfNullUnderOmitOptions(t *testing.T) {
	type values struct {
		SliceOE  *[]int          `json:",omitempty"`
		SliceOZ  *[]int          `json:",omitzero"`
		MapOE    *map[string]int `json:",omitempty"`
		PtrOE    **int           `json:",omitempty"`
		PtrOZ    **rootStruct    `json:",omitzero"`
		PtrBoth  **int           `json:",omitempty,omitzero"`
		ZeroS    zeroSlice       `json:",omitzero"`
		ZeroM    zeroMap         `json:",omitzero"`
		ZeroPtr  *zeroSlice      `json:",omitzero"`
		ZeroBoth zeroSlice       `json:",omitempty,omitzero"`
	}
	one, s, m := 1, []int(nil), map[string]int(nil)
	set, list := &one, []int{1}
	var p *int
	var r *rootStruct
	var z zeroSlice
	conforms(t,
		values{},
		values{SliceOE: &s, SliceOZ: &s, MapOE: &m, PtrOE: &p, PtrOZ: &r, PtrBoth: &p, ZeroPtr: &z},
		values{SliceOE: &list, PtrOE: &set, ZeroS: zeroSlice{1}, ZeroM: zeroMap{"a": 1}, ZeroBoth: zeroSlice{1}},
	)
}

func TestConformanceOfNullForAnUnnamedStructEmbeddingASchemer(t *testing.T) {
	type point = struct{ schemerPoint }
	p := &point{schemerPoint{1, 2}}
	conforms(t, struct{ P *point }{}, struct{ P *point }{p})
	conforms(t, []*point{nil, p})
	conforms(t, map[string]*point{"nil": nil, "set": p})
}
