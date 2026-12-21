package redaction

import (
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"testing"
)

// valueRedactions are the Rule sets the cross-check runs every document under.
func valueRedactions() map[string]Redaction {
	token := regexp.MustCompile(`tok_[a-z0-9]+`)
	return map[string]Redaction{
		"name":     NewRedaction().Keys("password", "Authorization"),
		"path":     NewRedaction().Add(NewRule(Path("$*.patient.*.name"), Marker("name"))),
		"mask":     NewRedaction().Add(NewRule(Path("$.tags"), Mask("tag"))).Add(NewRule(Path("$.patient"), Partial("patient"))),
		"patterns": NewRedaction().Pattern("token", token, nil).Prefixes("sk-", "ghp_"),
		"first":    NewRedaction().Add(NewRule(Path("$.a"), Mask("a"))).Keys("a"),
	}
}

// TestValueAgreesWithJSONBytes pins that Value redacts a decoded document as JSONBytes redacts its
// bytes: the decoded results are equal and both report the same replacement.
func TestValueAgreesWithJSONBytes(t *testing.T) {
	docs := []string{
		`{"password":"x","user":"u","n":1.50,"big":123456789012345678901234567890}`,
		`{"patient":{"name":"A"},"visit":{"patient":{"address":{"name":"B"}}},"patients":{"name":"C"}}`,
		`{"patients":[{"name":"Ann","age":3},[{"name":"Bo"}]],"tags":["abcdef",12345,{"a":1},["xyz",true,null]]}`,
		`{"patient":{"name":"Ann","ids":[1,2]},"other":{}}`,
		`{"a":["secret",5,{"b":1}],"msg":"use tok_abc123 and sk-live-1 now","tok_abc123":1}`,
		`{"Authorization":"Bearer x","h":{"Authorization":["a","b"]},"e":"\u00e9 \"q\" <b>","f":1e3}`,
		`["tok_zz9",{"password":null},"plain",0,false]`,
		`{"a":"\u0067hp_abcdef1234","b":"ghp_abc\/def123","c":"ok \/ \u00e9"}`,
		`"sk-abc"`,
		`17`,
		`null`,
	}
	for name, red := range valueRedactions() {
		r := New(red)
		for _, doc := range docs {
			out, wantRedacted, err := r.JSONBytes([]byte(doc))
			if err != nil {
				t.Fatalf("%s: JSONBytes(%s): %v", name, doc, err)
			}
			want, err := decodeJSON(out)
			if err != nil {
				t.Fatal(err)
			}
			in, err := decodeJSON([]byte(doc))
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Value(in)
			if err != nil {
				t.Fatalf("%s: Value(%s): %v", name, doc, err)
			}
			if !reflect.DeepEqual(got.Value, want) || got.Redacted != wantRedacted {
				t.Errorf("%s: Value(%s) = %v, %v, want %v, %v", name, doc, got.Value, got.Redacted, want, wantRedacted)
			}
		}
	}
}

// TestValueDoesNotChangeItsInput pins that Value returns a copy: the input is equal to its deep
// copy afterwards.
func TestValueDoesNotChangeItsInput(t *testing.T) {
	r := New(NewRedaction().Keys("password").Add(NewRule(Path("$.tags"), Mask("tag"))))
	doc := `{"password":"x","tags":["abc",["def"]],"n":{"password":[1],"k":"v"}}`
	in, _ := decodeJSON([]byte(doc))
	before, _ := decodeJSON([]byte(doc))
	got, err := r.Value(in)
	if err != nil || !got.Redacted {
		t.Fatalf("Value = %v, %v", got, err)
	}
	if !reflect.DeepEqual(in, before) {
		t.Errorf("input changed to %v, want %v", in, before)
	}
}

// TestValueRedactsHeaderAndValuesShapes pins that named map types are walked and returned as the
// type they are: a header name a Rule names, a path to a header, and content in unclaimed lists.
func TestValueRedactsHeaderAndValuesShapes(t *testing.T) {
	r := New(NewRedaction().Keys("Authorization").Add(NewRule(Path("$['Set-Cookie']"), Marker("cookie"))).
		Pattern("token", regexp.MustCompile(`tok_[a-z0-9]+`), nil))
	h := http.Header{"Authorization": {"Bearer a", "Bearer b"}, "Set-Cookie": {"s=1", "t=2"}, "X": {"see tok_abc1", "ok"}}
	got, err := r.Value(h)
	if err != nil || !got.Redacted {
		t.Fatalf("Value(header) = %v, %v", got, err)
	}
	out, ok := got.Value.(http.Header)
	if !ok {
		t.Fatalf("Value(header) is a %T, want http.Header", got.Value)
	}
	for _, k := range []string{"Authorization", "Set-Cookie"} {
		if len(out[k]) != 2 || out[k][0] == h[k][0] || out[k][1] == h[k][1] {
			t.Errorf("%s = %v, want each element replaced", k, out[k])
		}
	}
	if out["X"][0] == h["X"][0] || out["X"][1] != "ok" {
		t.Errorf("X = %v, want the token replaced and ok kept", out["X"])
	}
	if h["Authorization"][0] != "Bearer a" || h["X"][0] != "see tok_abc1" {
		t.Errorf("input header changed: %v", h)
	}

	q := url.Values{"Authorization": {"x"}, "q": {"fine"}}
	got, err = r.Value(q)
	if v, ok := got.Value.(url.Values); err != nil || !ok || v["Authorization"][0] == "x" || v["q"][0] != "fine" {
		t.Errorf("Value(values) = %v, %v", got, err)
	}

	got, err = r.Value(map[string]string{"Authorization": "x", "q": "fine"})
	if m, ok := got.Value.(map[string]string); err != nil || !ok || m["Authorization"] == "x" || m["q"] != "fine" {
		t.Errorf("Value(map[string]string) = %v, %v", got, err)
	}
}

// TestValueReportsNothingReplaced pins that a value no Rule claims is returned equal with nothing
// reported replaced.
func TestValueReportsNothingReplaced(t *testing.T) {
	r := New(NewRedaction().Keys("password"))
	in := map[string]any{"a": []any{1.5, "x", nil, true}, "b": map[string]any{}}
	got, err := r.Value(in)
	if err != nil || got.Redacted || !reflect.DeepEqual(got.Value, in) {
		t.Errorf("Value = %v, %v", got, err)
	}
}

// TestValueRefusesUnsupportedTypes pins that a value of a type Value cannot judge returns no
// content and ErrCannotRedact, at any depth.
func TestValueRefusesUnsupportedTypes(t *testing.T) {
	type s struct{ A string }
	r := New(NewRedaction().Keys("password"))
	for name, v := range map[string]any{
		"struct":    s{"x"},
		"pointer":   &s{"x"},
		"channel":   make(chan int),
		"func":      func() {},
		"int":       1,
		"nested":    map[string]any{"a": []any{s{"x"}}},
		"map key":   map[int]string{1: "x"},
		"nan":       map[string]any{"a": nanValue()},
		"claimed":   map[string]any{"password": make(chan int)},
		"nonstring": []any{map[string]any{"a": struct{}{}}},
	} {
		got, err := r.Value(v)
		if !errors.Is(err, ErrCannotRedact) || got.Value != nil || got.Redacted {
			t.Errorf("%s: Value = %v, %v, want nil, ErrCannotRedact", name, got, err)
		}
	}
}

func nanValue() float64 {
	zero := 0.0
	return zero / zero
}
