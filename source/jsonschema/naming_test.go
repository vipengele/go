package jsonschema

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"go.vipengele.org/jsonschema/internal/namefixture/alpha"
	"go.vipengele.org/jsonschema/internal/namefixture/beta"
	left "go.vipengele.org/jsonschema/internal/namefixture/left/dup"
	right "go.vipengele.org/jsonschema/internal/namefixture/right/dup"
)

type Item struct{ ID int }

type Page[T any] struct{ Items []T }

type Pair[K comparable, V any] struct {
	Key K
	Val V
}

func TestUniqueTypeNameIsTheDefName(t *testing.T) {
	wantSchema[Item](t, `{"$ref":"#/$defs/Item","$defs":{"Item":{"type":"object","properties":{"ID":{"type":"integer"}},"required":["ID"]}}}`)
}

func TestGenericInstantiationNameUsesItsArgumentsDefNames(t *testing.T) {
	wantSchema[Page[Item]](t, `{"$ref":"#/$defs/Page[Item]","$defs":{"Item":{"type":"object","properties":{"ID":{"type":"integer"}},"required":["ID"]},"Page[Item]":{"type":"object","properties":{"Items":{"type":["array","null"],"items":{"$ref":"#/$defs/Item"}}},"required":["Items"]}}}`)
}

func TestDefNamesNeverHoldASlash(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[Page[Item]](),
		reflect.TypeFor[Page[[]Item]](),
		reflect.TypeFor[Page[map[string]*Item]](),
		reflect.TypeFor[Page[Page[Item]]](),
		reflect.TypeFor[Pair[string, Item]](),
		reflect.TypeFor[Page[alpha.Thing]](),
	} {
		got := compactSchema(t, typ)
		for _, part := range strings.Split(got, `"$ref":"#/$defs/`)[1:] {
			name, _, _ := strings.Cut(part, `"`)
			if strings.Contains(name, "/") {
				t.Errorf("%s: a slash in the def name %q", typ, name)
			}
		}
	}
}

func TestGenericArgumentsRenderAsDefNames(t *testing.T) {
	tests := []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[Page[Item]](), "Page[Item]"},
		{reflect.TypeFor[Page[[]Item]](), "Page[[]Item]"},
		{reflect.TypeFor[Page[map[string]*Item]](), "Page[map[string]*Item]"},
		{reflect.TypeFor[Page[Page[Item]]](), "Page[Page[Item]]"},
		{reflect.TypeFor[Pair[string, Item]](), "Pair[string,Item]"},
		{reflect.TypeFor[Page[[3]int]](), "Page[[3]int]"},
		{reflect.TypeFor[Page[any]](), "Page[any]"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := compactSchema(t, tt.typ)
			if !strings.Contains(got, `"$ref":"#/$defs/`+tt.want+`"`) {
				t.Fatalf("schema has no def %q: %s", tt.want, got)
			}
		})
	}
}

type collisionRoot struct {
	A alpha.Thing
	B beta.Thing
	C Item
}

func TestCollidingNamesAreQualifiedByPackage(t *testing.T) {
	got := compactSchema(t, reflect.TypeFor[collisionRoot]())
	for _, name := range []string{`"alpha.Thing"`, `"beta.Thing"`, `"Item"`} {
		if !strings.Contains(got, name+`:{`) {
			t.Errorf("no def %s in %s", name, got)
		}
	}
	if strings.Contains(got, `"Thing"`) {
		t.Errorf("a colliding def kept its bare name: %s", got)
	}
}

type collidingGenerics struct {
	A Page[alpha.Thing]
	B Page[beta.Thing]
}

func TestGenericsWithCollidingArgumentsAreDistinct(t *testing.T) {
	got := compactSchema(t, reflect.TypeFor[collidingGenerics]())
	for _, name := range []string{`"Page[alpha.Thing]"`, `"Page[beta.Thing]"`} {
		if !strings.Contains(got, name+`:{`) {
			t.Errorf("no def %s in %s", name, got)
		}
	}
}

type collidingPackages struct {
	A left.Thing
	B right.Thing
}

func TestCollidingPackageNamesFailNamingBothImportPaths(t *testing.T) {
	_, err := For[collidingPackages]()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v, want *Error", err)
	}
	msg := e.Error()
	for _, want := range []string{"namefixture/left/dup.Thing", "namefixture/right/dup.Thing"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not name %q", msg, want)
		}
	}
}

type genericHolder struct {
	P Page[struct{ X int }]
}

func TestGenericWithAnAnonymousStructArgumentIsRefusedWithItsPath(t *testing.T) {
	_, err := For[genericHolder]()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v, want *Error", err)
	}
	if e.Path != "genericHolder.P" || !strings.Contains(e.Reason, "type arguments") {
		t.Fatalf("Path = %q, Reason = %q", e.Path, e.Reason)
	}
}

func TestPackageNameSkipsAMajorVersionSuffix(t *testing.T) {
	for path, want := range map[string]string{
		"v2":                      "v2",
		"example.com/foo":         "foo",
		"example.com/foo/v2":      "foo",
		"example.com/foo/v12":     "foo",
		"example.com/foo/v2/bar":  "bar",
		"example.com/foo/version": "version",
		"example.com/foo/v2beta":  "v2beta",
	} {
		if got := packageName(path); got != want {
			t.Errorf("packageName(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestParserRendersNestedGenericArguments(t *testing.T) {
	tests := map[string]string{
		"int":                              "int",
		"pkg.A[pkg.B[int]],pkg.C":          "A[B[int]],C",
		"pkg.A[pkg.B[pkg.C[int]]],pkg.D":   "A[B[C[int]]],D",
		"[3]int,map[string]pkg.A,[]*pkg.B": "[3]int,map[string]A,[]*B",
		"interface {},string":              "any,string",
		"pkg.Foo[a.B":                      "Foo[B]",
	}
	for in, want := range tests {
		p := parser{s: in}
		got, err := p.list()
		if err != nil || got != want {
			t.Errorf("list(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestParserRefusesWhatItCannotName(t *testing.T) {
	for _, in := range []string{
		"struct { X int }",
		"[3",
		"map[string",
		"map[string]",
		"func()",
		"",
	} {
		p := parser{s: in}
		got, err := p.list()
		if err == nil || got != "" {
			t.Errorf("list(%q) = %q, %v; want an error and no name", in, got, err)
		}
		p = parser{s: in}
		got, err = p.typ()
		if err == nil || got != "" {
			t.Errorf("typ(%q) = %q, %v; want an error and no name", in, got, err)
		}
	}
}

func TestNamingAGenericWithUnnameableArgumentsReturnsNoName(t *testing.T) {
	d := &def{typ: reflect.TypeFor[Page[struct{ X int }]](), path: "p"}
	n := namer{byType: map[string]*def{}, qualified: map[*def]bool{}}
	got, err := n.name(d, map[*def]string{}, map[*def]bool{})
	var e *Error
	if !errors.As(err, &e) || got != "" || e.Path != "p" {
		t.Fatalf("name = %q, %v", got, err)
	}
}
