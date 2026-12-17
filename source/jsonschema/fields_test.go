package jsonschema

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// orderedKeys returns the keys of the JSON object raw in the order written.
func orderedKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %s", raw)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

// rootProperties returns the property names and the required names of the
// struct schema that Generate writes for typ, in order.
func rootProperties(t *testing.T, typ reflect.Type) (properties, required []string) {
	t.Helper()
	b, err := Generate(typ)
	if err != nil {
		t.Fatalf("Generate(%s): %v", typ, err)
	}
	var doc struct {
		Properties json.RawMessage `json:"properties"`
		Required   []string        `json:"required"`
		Ref        string          `json:"$ref"`
		Defs       map[string]struct {
			Properties json.RawMessage `json:"properties"`
			Required   []string        `json:"required"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Ref == "" {
		return orderedKeys(t, doc.Properties), doc.Required
	}
	def := doc.Defs[strings.TrimPrefix(doc.Ref, "#/$defs/")]
	if len(def.Properties) == 0 {
		return nil, def.Required
	}
	return orderedKeys(t, def.Properties), def.Required
}

type tagged struct {
	Plain     string
	Renamed   string `json:"renamed"`
	Skipped   string `json:"-"`
	YAMLOnly  string `yaml:"other" config:"x" doc:"y"`
	unexposed string
}

// structWithTag builds a struct of one field of type typ named A, whose tag
// go vet and staticcheck would flag if it were written as a literal.
func structWithTag(typ reflect.Type, tag string) reflect.Type {
	return reflect.StructOf([]reflect.StructField{{Name: "A", Type: typ, Tag: reflect.StructTag(tag)}})
}

func TestDashWithACommaNamesTheField(t *testing.T) {
	typ := structWithTag(reflect.TypeFor[string](), `json:"-,"`)
	props, _ := rootProperties(t, typ)
	if !slices.Equal(props, []string{"-"}) {
		t.Fatalf("properties = %v", props)
	}
}

func TestUnexportedFieldsAreSkipped(t *testing.T) {
	props, _ := rootProperties(t, reflect.TypeFor[tagged]())
	if slices.Contains(props, "unexposed") || (tagged{unexposed: "x"}).unexposed == "" {
		t.Fatalf("properties = %v", props)
	}
}

func TestFieldNamesFollowTheJSONTag(t *testing.T) {
	props, req := rootProperties(t, reflect.TypeFor[tagged]())
	if want := []string{"Plain", "renamed", "YAMLOnly"}; !slices.Equal(props, want) {
		t.Fatalf("properties = %v, want %v", props, want)
	}
	if want := []string{"Plain", "renamed", "YAMLOnly"}; !slices.Equal(req, want) {
		t.Fatalf("required = %v, want %v", req, want)
	}
}

func TestOnlyTheJSONTagIsRead(t *testing.T) {
	wantSchema[struct {
		A string `yaml:"a" config:"b" doc:"c" validate:"required"`
	}](t, `{"type":"object","properties":{"A":{"type":"string"}},"required":["A"]}`)
}

func TestUnknownOptionsAreRefused(t *testing.T) {
	t.Run("a typo", func(t *testing.T) {
		wantErrorOf(t, structWithTag(reflect.TypeFor[string](), `json:"a,omitemtpy"`), reflect.TypeFor[string](), "A", `"omitemtpy"`)
	})
	t.Run("string", func(t *testing.T) {
		wantErrorOf(t, structWithTag(reflect.TypeFor[int](), `json:"n,string"`), reflect.TypeFor[int](), "A", `"string"`)
	})
	t.Run("after a known option", func(t *testing.T) {
		wantErrorOf(t, structWithTag(reflect.TypeFor[string](), `json:",omitempty,inline"`), reflect.TypeFor[string](), "A", `"inline"`)
	})
}

func TestRequiredAndNullByTagAndKind(t *testing.T) {
	type values struct {
		Str      string
		Ptr      *string
		PtrOmit  *string `json:",omitempty"`
		Slice    []int
		SliceOE  []int `json:",omitempty"`
		SliceOZ  []int `json:",omitzero"`
		Map      map[string]int
		MapOE    map[string]int `json:",omitempty"`
		MapOZ    map[string]int `json:",omitzero"`
		StrOE    string         `json:",omitempty"`
		StrOZ    string         `json:",omitzero"`
		StructOE rootStruct     `json:",omitempty"`
		StructOZ rootStruct     `json:",omitzero"`
		ArrOE    [2]int         `json:",omitempty"`
		ArrOZ    [2]int         `json:",omitzero"`
		EmptyArr [0]int         `json:",omitempty"`
		Any      any
		AnyOE    any `json:",omitempty"`
	}
	props, req := rootProperties(t, reflect.TypeFor[values]())
	wantReq := []string{"Str", "Slice", "Map", "StructOE", "ArrOE", "Any"}
	if !slices.Equal(req, wantReq) {
		t.Errorf("required = %v, want %v", req, wantReq)
	}
	if len(props) != 18 {
		t.Errorf("%d properties, want 18", len(props))
	}

	got := compactSchema(t, reflect.TypeFor[values]())
	for _, want := range []string{
		`"Ptr":{"type":["string","null"]}`,
		`"PtrOmit":{"type":"string"}`,
		`"Slice":{"type":["array","null"],"items":{"type":"integer"}}`,
		`"SliceOE":{"type":"array","items":{"type":"integer"}}`,
		`"SliceOZ":{"type":"array","items":{"type":"integer"}}`,
		`"Map":{"type":["object","null"],"additionalProperties":{"type":"integer"}}`,
		`"MapOE":{"type":"object","additionalProperties":{"type":"integer"}}`,
		`"MapOZ":{"type":"object","additionalProperties":{"type":"integer"}}`,
		`"Any":{}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("schema lacks %s\n%s", want, got)
		}
	}
}

type embeddedBase struct {
	ID   int
	Name string `json:",omitempty"`
}

type embeddedPtrOwner struct {
	*embeddedBase
	Own string
}

type embeddedValueOwner struct {
	embeddedBase
	Own string
}

type embeddedNamed struct {
	embeddedBase `json:"base"`
	Own          string
}

type embeddedShadow struct {
	embeddedBase
	ID string
}

type embeddedTaggedBeatsUntagged struct {
	embeddedBase
	Other int `json:"ID"`
}

type embeddedLeft struct{ Dup int }

type embeddedRight struct{ Dup int }

type embeddedTie struct {
	embeddedLeft
	embeddedRight
	Own int
}

type embeddedTieTagged struct {
	embeddedLeft
	embeddedRight
	Own int `json:"Dup"`
}

type embeddedDeep struct {
	embeddedValueOwner
	Top int
}

type ExportedInt int

type embeddedNonStruct struct {
	ExportedInt
	Own int
}

type embeddedUnexportedInt int

type embeddedUnexportedNonStruct struct {
	embeddedUnexportedInt
	Own int
}

type ExportedBase struct{ Exp int }

type embeddedExportedPtr struct {
	*ExportedBase
	Own int
}

func TestEmbeddingFollowsEncodingJSON(t *testing.T) {
	tests := []struct {
		name  string
		typ   reflect.Type
		props []string
		req   []string
		vals  []any
	}{
		{"embedded pointer is optional", reflect.TypeFor[embeddedPtrOwner](), []string{"ID", "Name", "Own"}, []string{"Own"},
			[]any{embeddedPtrOwner{}, embeddedPtrOwner{embeddedBase: &embeddedBase{ID: 1, Name: "n"}, Own: "o"}}},
		{"embedded struct is flattened", reflect.TypeFor[embeddedValueOwner](), []string{"ID", "Name", "Own"}, []string{"ID", "Own"},
			[]any{embeddedValueOwner{embeddedBase{1, "n"}, "o"}, embeddedValueOwner{}}},
		{"embedded with a name is a property", reflect.TypeFor[embeddedNamed](), []string{"base", "Own"}, []string{"base", "Own"},
			[]any{embeddedNamed{}}},
		{"shallower field wins", reflect.TypeFor[embeddedShadow](), []string{"Name", "ID"}, []string{"ID"},
			[]any{embeddedShadow{embeddedBase{1, "n"}, "x"}}},
		{"tagged beats untagged at equal depth", reflect.TypeFor[embeddedTaggedBeatsUntagged](), []string{"Name", "ID"}, []string{"ID"},
			[]any{embeddedTaggedBeatsUntagged{embeddedBase{1, "n"}, 2}}},
		{"an unresolved tie drops the name", reflect.TypeFor[embeddedTie](), []string{"Own"}, []string{"Own"},
			[]any{embeddedTie{}}},
		{"a tagged field beats an equal-depth tie", reflect.TypeFor[embeddedTieTagged](), []string{"Dup"}, []string{"Dup"},
			[]any{embeddedTieTagged{}}},
		{"embedding two levels deep", reflect.TypeFor[embeddedDeep](), []string{"ID", "Name", "Own", "Top"}, []string{"ID", "Own", "Top"},
			[]any{embeddedDeep{}}},
		{"an exported embedded non-struct is a property", reflect.TypeFor[embeddedNonStruct](), []string{"ExportedInt", "Own"}, []string{"ExportedInt", "Own"},
			[]any{embeddedNonStruct{}}},
		{"an unexported embedded non-struct is skipped", reflect.TypeFor[embeddedUnexportedNonStruct](), []string{"Own"}, []string{"Own"},
			[]any{embeddedUnexportedNonStruct{embeddedUnexportedInt: 7}}},
		{"an exported embedded pointer is flattened and optional", reflect.TypeFor[embeddedExportedPtr](), []string{"Exp", "Own"}, []string{"Own"},
			[]any{embeddedExportedPtr{}, embeddedExportedPtr{ExportedBase: &ExportedBase{Exp: 1}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			props, req := rootProperties(t, tt.typ)
			if !slices.Equal(props, tt.props) {
				t.Errorf("properties = %v, want %v", props, tt.props)
			}
			if !slices.Equal(req, tt.req) {
				t.Errorf("required = %v, want %v", req, tt.req)
			}
			for _, v := range tt.vals {
				raw, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				written := orderedKeys(t, raw)
				assertWrittenKeys(t, tt.props, tt.req, written)
			}
		})
	}
}

// assertWrittenKeys checks that written is a subsequence of props, in the
// same order, and that it holds every required name: encoding/json writes the
// properties the schema lists, in the order it lists them.
func assertWrittenKeys(t *testing.T, props, required, written []string) {
	t.Helper()
	pos := 0
	for _, k := range written {
		i := slices.Index(props[pos:], k)
		if i < 0 {
			t.Errorf("encoding/json wrote %v, which is not in order within properties %v", written, props)
			return
		}
		pos += i + 1
	}
	for _, r := range required {
		if !slices.Contains(written, r) {
			t.Errorf("required %q is not written: %v", r, written)
		}
	}
}

func TestEmbeddedPointerWritesAllItsFieldsOrNone(t *testing.T) {
	props, _ := rootProperties(t, reflect.TypeFor[embeddedPtrOwner]())

	nonNil := embeddedPtrOwner{embeddedBase: &embeddedBase{ID: 1, Name: "n"}, Own: "o"}
	raw, err := json.Marshal(nonNil)
	if err != nil {
		t.Fatal(err)
	}
	if got := orderedKeys(t, raw); !slices.Equal(got, props) {
		t.Errorf("non-nil pointer wrote %v, properties are %v", got, props)
	}

	raw, err = json.Marshal(embeddedPtrOwner{Own: "o"})
	if err != nil {
		t.Fatal(err)
	}
	if got := orderedKeys(t, raw); !slices.Equal(got, []string{"Own"}) {
		t.Errorf("nil pointer wrote %v, want only Own", got)
	}
}

func TestEmbeddedPointerFieldKeepsItsOwnNullability(t *testing.T) {
	type withPtr struct {
		P *int
		S []int
	}
	type owner struct {
		*withPtr
	}
	got := compactSchema(t, reflect.TypeFor[owner]())
	for _, want := range []string{`"P":{"type":["integer","null"]}`, `"S":{"type":["array","null"],"items":{"type":"integer"}}`} {
		if !strings.Contains(got, want) {
			t.Errorf("schema lacks %s\n%s", want, got)
		}
	}
	if strings.Contains(got, `"required"`) {
		t.Errorf("a field promoted through an embedded pointer is required: %s", got)
	}
}

type plainX struct{ X int }

type taggedX struct {
	X string `json:"X"`
}

type taggedAfterPlain struct {
	plainX
	taggedX
}

type taggedBeforePlain struct {
	taggedX
	plainX
}

type shadowAmongOthers struct {
	embeddedBase
	ID  string
	Own int
}

func TestTaggedFieldWinsAtEqualDepthWhicheverComesFirst(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[taggedAfterPlain](), reflect.TypeFor[taggedBeforePlain]()} {
		if b := compactSchema(t, typ); !strings.Contains(b, `"X":{"type":"string"}`) {
			t.Errorf("%s: X is not the tagged string field\n%s", typ, b)
		}
		raw, err := json.Marshal(reflect.New(typ).Interface())
		if err != nil {
			t.Fatal(err)
		}
		if got := string(raw); got != `{"X":""}` {
			t.Errorf("%s: encoding/json wrote %s", typ, got)
		}
	}
}

func TestShadowedFieldIsDroppedWhenOtherNamesSortBetween(t *testing.T) {
	props, req := rootProperties(t, reflect.TypeFor[shadowAmongOthers]())
	if want := []string{"Name", "ID", "Own"}; !slices.Equal(props, want) {
		t.Errorf("properties = %v, want %v", props, want)
	}
	if b := compactSchema(t, reflect.TypeFor[shadowAmongOthers]()); !strings.Contains(b, `"ID":{"type":"string"}`) {
		t.Errorf("ID is not the shallower string field\n%s", b)
	}
	raw, err := json.Marshal(shadowAmongOthers{})
	if err != nil {
		t.Fatal(err)
	}
	assertWrittenKeys(t, props, req, orderedKeys(t, raw))
}

func TestFieldsOfAnEmptyStructAreNone(t *testing.T) {
	if got := structFields(reflect.TypeFor[struct{}]()); len(got) != 0 {
		t.Errorf("structFields = %v", got)
	}
}

type describedInner struct {
	Deep string `description:"the deep one"`
}

type describedEmbedded struct {
	Promoted string `description:"promoted keeps it"`
}

type describedRoot struct {
	describedEmbedded
	Scalar   string            `description:"a scalar"`
	Slice    []string          `description:"a slice"`
	Ptr      *int              `description:"a pointer"`
	Map      map[string]string `description:"a map"`
	Ref      describedInner    `description:"a ref"`
	NullRef  *describedInner   `description:"a nullable ref"`
	Plain    describedInner
	Other    describedInner `description:"another ref"`
	Empty    string         `description:""`
	Quoted   string         `description:"say \"hi\" <&>"`
	Dropped  string         `json:"-" description:"never seen"`
	hidden   string         `description:"never seen"`
	Schemed  schemerPoint   `description:"a schemer"`
	NullTime *time.Time     `description:"a time"`
}

func describedProps(t *testing.T) map[string]map[string]json.RawMessage {
	t.Helper()
	b, err := Generate(reflect.TypeFor[describedRoot]())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs map[string]struct {
			Properties map[string]map[string]json.RawMessage `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Defs["describedRoot"].Properties
}

func TestDescriptionTagBecomesThePropertyDescription(t *testing.T) {
	props := describedProps(t)
	want := map[string]string{
		"Scalar":   "a scalar",
		"Slice":    "a slice",
		"Ptr":      "a pointer",
		"Map":      "a map",
		"Ref":      "a ref",
		"NullRef":  "a nullable ref",
		"Other":    "another ref",
		"Promoted": "promoted keeps it",
		"Quoted":   `say "hi" <&>`,
		"Schemed":  "a schemer",
		"NullTime": "a time",
	}
	for name, desc := range want {
		raw, ok := props[name]["description"]
		var got string
		if ok {
			_ = json.Unmarshal(raw, &got)
		}
		if got != desc {
			t.Errorf("%s description = %q, want %q", name, got, desc)
		}
	}
	for _, name := range []string{"Plain", "Empty", "Dropped", "hidden"} {
		if p, ok := props[name]; ok && p["description"] != nil {
			t.Errorf("%s has a description: %s", name, p["description"])
		}
	}
	if _, ok := props["Dropped"]; ok {
		t.Error("a json:\"-\" field has a property")
	}
	if _, ok := props["hidden"]; ok || (describedRoot{hidden: "x"}).hidden == "" {
		t.Error("an unexported field has a property")
	}
}

func TestDescriptionSitsOnTheOutermostSchema(t *testing.T) {
	props := describedProps(t)
	if _, ok := props["NullRef"]["anyOf"]; !ok {
		t.Fatalf("NullRef = %v, want an anyOf", props["NullRef"])
	}
	if props["NullRef"]["description"] == nil {
		t.Fatal("the description is not on the anyOf")
	}
	if _, ok := props["Ref"]["$ref"]; !ok || props["Ref"]["description"] == nil {
		t.Fatalf("Ref = %v, want a description beside $ref", props["Ref"])
	}
	var ptrType []string
	if err := json.Unmarshal(props["Ptr"]["type"], &ptrType); err != nil || !slices.Equal(ptrType, []string{"integer", "null"}) {
		t.Fatalf("Ptr type = %s", props["Ptr"]["type"])
	}
}

func TestDescriptionDoesNotLeakBetweenFieldsOrIntoTheDefinition(t *testing.T) {
	b, err := Generate(reflect.TypeFor[describedRoot]())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs map[string]map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if d := doc.Defs["describedInner"]["description"]; d != nil {
		t.Fatalf("the definition has a description: %s", d)
	}
	props := describedProps(t)
	if props["Plain"]["description"] != nil {
		t.Fatalf("Plain = %v", props["Plain"])
	}
	if string(props["Ref"]["description"]) != `"a ref"` || string(props["Other"]["description"]) != `"another ref"` {
		t.Fatalf("Ref = %v, Other = %v", props["Ref"], props["Other"])
	}
}
