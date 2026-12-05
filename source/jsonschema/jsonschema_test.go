package jsonschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// compactSchema generates the schema of t and returns it as compact JSON
// without the $schema member, so a test states only what it is about.
func compactSchema(t *testing.T, typ reflect.Type) string {
	t.Helper()
	b, err := Generate(typ)
	if err != nil {
		t.Fatalf("Generate(%s): %v", typ, err)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(buf.String(), `"$schema":"`+schemaURI+`"`, "", 1)
	s = strings.Replace(s, "{,", "{", 1)
	return s
}

func wantSchema[T any](t *testing.T, want string) {
	t.Helper()
	if got := compactSchema(t, reflect.TypeFor[T]()); got != want {
		t.Fatalf("schema of %s\n got: %s\nwant: %s", reflect.TypeFor[T](), got, want)
	}
}

// wantError asserts that generating the schema of T fails with an *Error
// whose Type, Path and a fragment of Reason are as given.
func wantError[T any](t *testing.T, typ reflect.Type, path, reason string) {
	t.Helper()
	wantErrorOf(t, reflect.TypeFor[T](), typ, path, reason)
}

func wantErrorOf(t *testing.T, root, typ reflect.Type, path, reason string) {
	t.Helper()
	_, err := Generate(root)
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("Generate(%s) error = %v, want *Error", root, err)
	}
	if e.Type != typ {
		t.Errorf("Type = %v, want %v", e.Type, typ)
	}
	if e.Path != path {
		t.Errorf("Path = %q, want %q", e.Path, path)
	}
	if !strings.Contains(e.Reason, reason) {
		t.Errorf("Reason = %q, want it to contain %q", e.Reason, reason)
	}
}

type rootStruct struct{ A string }

type rootNamedString string

type rootNamedSlice []rootStruct

func TestRoots(t *testing.T) {
	t.Run("a struct is a $ref to its def", func(t *testing.T) {
		wantSchema[rootStruct](t, `{"$ref":"#/$defs/rootStruct","$defs":{"rootStruct":{"type":"object","properties":{"A":{"type":"string"}},"required":["A"]}}}`)
	})
	t.Run("a pointer root is dereferenced and not nullable", func(t *testing.T) {
		wantSchema[*rootStruct](t, `{"$ref":"#/$defs/rootStruct","$defs":{"rootStruct":{"type":"object","properties":{"A":{"type":"string"}},"required":["A"]}}}`)
	})
	t.Run("a pointer to a pointer root is dereferenced", func(t *testing.T) {
		wantSchema[**rootNamedString](t, `{"$ref":"#/$defs/rootNamedString","$defs":{"rootNamedString":{"type":"string"}}}`)
	})
	t.Run("a root with no def is inlined beside $schema", func(t *testing.T) {
		wantSchema[int](t, `{"type":"integer"}`)
	})
	t.Run("an unnamed slice root is inlined with its element def", func(t *testing.T) {
		wantSchema[[]rootStruct](t, `{"type":"array","items":{"$ref":"#/$defs/rootStruct"},"$defs":{"rootStruct":{"type":"object","properties":{"A":{"type":"string"}},"required":["A"]}}}`)
	})
	t.Run("a slice root is never nullable", func(t *testing.T) {
		wantSchema[[]string](t, `{"type":"array","items":{"type":"string"}}`)
	})
	t.Run("a map root is never nullable", func(t *testing.T) {
		wantSchema[map[string]bool](t, `{"type":"object","additionalProperties":{"type":"boolean"}}`)
	})
	t.Run("a named slice root is a def", func(t *testing.T) {
		wantSchema[rootNamedSlice](t, `{"$ref":"#/$defs/rootNamedSlice","$defs":{"rootNamedSlice":{"type":"array","items":{"$ref":"#/$defs/rootStruct"}},"rootStruct":{"type":"object","properties":{"A":{"type":"string"}},"required":["A"]}}}`)
	})
	t.Run("any is the empty schema", func(t *testing.T) {
		wantSchema[any](t, `{}`)
	})
}

func TestGenerateIsDeterministic(t *testing.T) {
	typ := reflect.TypeFor[nodeTree]()
	first, err := Generate(typ)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		again, err := Generate(typ)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, again) {
			t.Fatalf("Generate returned different bytes\n%s\n%s", first, again)
		}
	}
}

func TestOutputForm(t *testing.T) {
	b, err := For[rootStruct]()
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"$schema\": \"https://json-schema.org/draft/2020-12/schema\",\n  \"$ref\": \"#/$defs/rootStruct\",\n  \"$defs\": {\n    \"rootStruct\": {\n      \"type\": \"object\",\n      \"properties\": {\n        \"A\": {\n          \"type\": \"string\"\n        }\n      },\n      \"required\": [\n        \"A\"\n      ]\n    }\n  }\n}\n"
	if string(b) != want {
		t.Fatalf("got %q\nwant %q", b, want)
	}
}

func TestForEqualsGenerate(t *testing.T) {
	a, err := For[rootStruct]()
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(reflect.TypeFor[rootStruct]())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("For and Generate differ")
	}
}

func TestGenerateNilType(t *testing.T) {
	_, err := Generate(nil)
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v, want *Error", err)
	}
}

type nodeTree struct {
	Children []nodeTree
	Next     *nodeTree
}

func TestRecursiveTypeTerminatesThroughRef(t *testing.T) {
	wantSchema[nodeTree](t, `{"$ref":"#/$defs/nodeTree","$defs":{"nodeTree":{"type":"object","properties":{"Children":{"type":["array","null"],"items":{"$ref":"#/$defs/nodeTree"}},"Next":{"anyOf":[{"$ref":"#/$defs/nodeTree"},{"type":"null"}]}},"required":["Children"]}}}`)
}

type pingNode struct{ Pong *pongNode }

type pongNode struct{ Ping []pingNode }

func TestMutuallyRecursiveTypes(t *testing.T) {
	wantSchema[pingNode](t, `{"$ref":"#/$defs/pingNode","$defs":{"pingNode":{"type":"object","properties":{"Pong":{"anyOf":[{"$ref":"#/$defs/pongNode"},{"type":"null"}]}}},"pongNode":{"type":"object","properties":{"Ping":{"type":["array","null"],"items":{"$ref":"#/$defs/pingNode"}}},"required":["Ping"]}}}`)
}
