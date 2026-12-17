package jsonschema

import (
	"encoding/json"
	"math"
	"testing"
)

func TestDocumentEncodesInTheFixedForm(t *testing.T) {
	item := &def{name: "Item", body: &schema{
		types: []string{"object"},
		properties: []property{
			{"zeta", &schema{types: []string{"string"}, pattern: "^<a&b>$"}},
			{"alpha", &schema{types: []string{"integer", "null"}, minimum: unsignedBound(0), maximum: unsignedBound(math.MaxUint64)}},
		},
		required: []string{"zeta"},
	}}
	account := &def{name: "Account", body: &schema{
		types:                []string{"object"},
		additionalProperties: &schema{ref: item},
		propertyNames:        &schema{pattern: "^[a-z]+$"},
	}}
	root := &schema{ref: account}
	doc := document{root: root, defs: []*def{item, account}}

	got, err := doc.encode()
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$ref": "#/$defs/Account",
  "$defs": {
    "Account": {
      "type": "object",
      "propertyNames": {
        "pattern": "^[a-z]+$"
      },
      "additionalProperties": {
        "$ref": "#/$defs/Item"
      }
    },
    "Item": {
      "type": "object",
      "properties": {
        "zeta": {
          "type": "string",
          "pattern": "^<a&b>$"
        },
        "alpha": {
          "type": [
            "integer",
            "null"
          ],
          "minimum": 0,
          "maximum": 18446744073709551615
        }
      },
      "required": [
        "zeta"
      ]
    }
  }
}
`
	if string(got) != want {
		t.Fatalf("bytes differ\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestSchemaKeyOrder(t *testing.T) {
	two, three := 2, 3
	s := &schema{
		types:                []string{"array"},
		format:               "f",
		contentEncoding:      "e",
		pattern:              "p",
		minimum:              signedBound(math.MinInt64),
		maximum:              signedBound(math.MaxInt64),
		items:                &schema{},
		minItems:             &two,
		maxItems:             &three,
		properties:           []property{{"a", &schema{}}},
		required:             []string{"a"},
		propertyNames:        &schema{},
		additionalProperties: &schema{},
		anyOf:                []*schema{{}},
		ref:                  &def{name: "D"},
	}
	var keys []string
	for _, m := range s.members() {
		keys = append(keys, m.key)
	}
	want := []string{"type", "format", "contentEncoding", "pattern", "minimum", "maximum", "items",
		"minItems", "maxItems", "properties", "required", "propertyNames", "additionalProperties", "anyOf", "$ref"}
	if len(keys) != len(want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys = %v, want %v", keys, want)
		}
	}
}

func TestInlineRootIsWrittenBesideTheDialect(t *testing.T) {
	got, err := document{root: &schema{types: []string{"integer"}}}.encode()
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"$schema\": \"https://json-schema.org/draft/2020-12/schema\",\n  \"type\": \"integer\"\n}\n"
	if string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestEmptySchemaIsAnEmptyObject(t *testing.T) {
	got, err := document{root: &schema{items: &schema{}, types: []string{"array"}}}.encode()
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"$schema\": \"https://json-schema.org/draft/2020-12/schema\",\n  \"type\": \"array\",\n  \"items\": {}\n}\n"
	if string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDescriptionLeadsTheMembers(t *testing.T) {
	s := &schema{description: "d", types: []string{"string"}, format: "f"}
	if got := string(s.members().compact()); got != `{"description":"d","type":"string","format":"f"}` {
		t.Fatalf("got %s", got)
	}
	ref := &schema{description: "d", ref: &def{name: "D"}}
	if got := string(ref.members().compact()); got != `{"description":"d","$ref":"#/$defs/D"}` {
		t.Fatalf("got %s", got)
	}
}

func TestDescriptionIsWrittenBesideARawSchema(t *testing.T) {
	raw := json.RawMessage(`{"type":"string","description":"own","pattern":"x"}`)
	got := string((&schema{raw: raw, description: "field"}).members().compact())
	if want := `{"description":"field","type":"string","pattern":"x"}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	got = string((&schema{raw: raw}).members().compact())
	if got != string(raw) {
		t.Fatalf("got %s, want %s", got, raw)
	}
}
