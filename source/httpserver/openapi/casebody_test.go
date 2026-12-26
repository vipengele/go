package openapi

import (
	"strings"
	"testing"
)

const bodyDocument = `{
  "openapi": "3.1.0", "info": {"title": "t", "version": "1"},
  "components": {"schemas": {
    "Node": {"type": "object", "required": ["name"], "properties": {
      "name": {"type": "string"}, "child": {"$ref": "#/components/schemas/Node"}}},
    "Counted": {"allOf": [{"properties": {"count": {"type": "integer"}}}]},
    "Loop": {"allOf": [{"$ref": "#/components/schemas/Loop"}], "properties": {"looped": {"type": "string"}}}
  }},
  "paths": {
    "/body": {"post": {"operationId": "body", "responses": {"204": {"description": "d"}},
      "requestBody": {"content": {"application/json": {"schema": {
        "type": "object", "required": ["title"],
        "properties": {
          "title": {"type": "string"},
          "kind": {"enum": ["a", "b"]},
          "none": false,
          "tags": {"type": "array", "items": {"type": "object", "required": ["name"],
            "properties": {"name": {"type": "string"}}}},
          "node": {"$ref": "#/components/schemas/Node"},
          "extra": {"type": "object", "additionalProperties": {"type": "integer"},
            "properties": {"own": {"type": "string"}}, "patternProperties": {"^p-": {"type": "boolean"}}},
          "closed": {"type": "object", "additionalProperties": true, "unevaluatedProperties": {}},
          "rest": {"type": "object", "unevaluatedProperties": {"type": "integer"}},
          "shut": {"type": "object", "unevaluatedProperties": false},
          "evaluated": {"type": "object", "properties": {
            "all": {"allOf": [{"properties": {"count": {"type": "integer"}}}], "unevaluatedProperties": {"type": "string"}},
            "ref": {"$ref": "#/components/schemas/Counted", "unevaluatedProperties": {"type": "string"}},
            "pattern": {"allOf": [{"patternProperties": {"^c": {"type": "integer"}}}], "unevaluatedProperties": {"type": "string"}},
            "additional": {"allOf": [{"additionalProperties": {"type": "integer"}}], "unevaluatedProperties": {"type": "string"}},
            "unevaluated": {"allOf": [{"unevaluatedProperties": {"type": "integer"}}], "unevaluatedProperties": {"type": "string"}},
            "any": {"anyOf": [{"properties": {"count": {"type": "integer"}}}, {}], "unevaluatedProperties": {"type": "string"}},
            "one": {"oneOf": [{"properties": {"count": {"type": "integer"}}}, {"required": ["other"]}], "unevaluatedProperties": {"type": "string"}},
            "then": {"if": {"required": ["other"]}, "then": {"properties": {"count": {"type": "integer"}}}, "unevaluatedProperties": {"type": "string"}},
            "otherwise": {"if": {"properties": {"count": {"type": "integer"}}}, "else": {}, "unevaluatedProperties": {"type": "string"}},
            "dependent": {"dependentSchemas": {"other": {"properties": {"count": {"type": "integer"}}}}, "unevaluatedProperties": {"type": "string"}},
            "everyAny": {"anyOf": [{"properties": {"count": {"type": "integer"}}}, {"properties": {"count": {"type": "boolean"}}}], "unevaluatedProperties": {"type": "string"}},
            "everyOne": {"oneOf": [{"properties": {"count": {"type": "integer"}}}, {"properties": {"count": {"type": "boolean"}}}], "unevaluatedProperties": {"type": "string"}},
            "everyShared": {"anyOf": [{"$ref": "#/components/schemas/Counted"}, {"$ref": "#/components/schemas/Counted"}], "unevaluatedProperties": {"type": "string"}},
            "everyThen": {"if": {"required": ["other"]}, "then": {"properties": {"count": {"type": "integer"}}}, "else": {"properties": {"count": {"type": "boolean"}}}, "unevaluatedProperties": {"type": "string"}},
            "everyIf": {"if": {"properties": {"count": {"type": "integer"}}}, "else": {"properties": {"count": {"type": "boolean"}}}, "unevaluatedProperties": {"type": "string"}},
            "everyDependent": {"dependentSchemas": {"count": {"properties": {"count": {"type": "integer"}}}}, "unevaluatedProperties": {"type": "string"}}
          }}
        },
        "allOf": [{"properties": {"all": {"type": "integer"}}}],
        "anyOf": [{"properties": {"any": {"type": "integer"}}}, {"properties": {"any": {"type": "string"}}}],
        "oneOf": [{"properties": {"one": {"type": "integer"}}}],
        "if": {"properties": {"when": {"type": "integer"}}},
        "then": {"properties": {"then": {"type": "integer"}}},
        "else": {"properties": {"else": {"type": "integer"}}},
        "dependentSchemas": {"title": {"properties": {"dependent": {"type": "integer"}}}}
      }}}}}},
    "/loop": {"post": {"operationId": "loop", "responses": {"204": {"description": "d"}},
      "requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Loop"}}}}}},
    "/several": {"post": {"operationId": "several", "responses": {"204": {"description": "d"}},
      "requestBody": {"content": {
        "application/json": {"schema": {"properties": {"a": {"type": "string"}}}},
        "application/merge-patch+json": {"schema": {"properties": {"a": {"type": "integer"}, "b": {}}}},
        "text/plain": {"schema": {"properties": {"c": {}}}}}}}},
    "/any": {"post": {"operationId": "any", "responses": {"204": {"description": "d"}},
      "requestBody": {"content": {"*/*": {"schema": {"properties": {"a": {}}}}}}}},
    "/range": {"post": {"operationId": "range", "responses": {"204": {"description": "d"}},
      "requestBody": {"content": {"application/*": {}}}}},
    "/text": {"post": {"operationId": "text", "responses": {"204": {"description": "d"}},
      "requestBody": {"content": {"text/plain": {}}}}},
    "/none": {"post": {"operationId": "none", "responses": {"204": {"description": "d"}}}}
  }
}`

func TestLoadCasesChecksTheNamedMembersOfABody(t *testing.T) {
	tests := []struct {
		name      string
		operation string // "body" when empty
		body      string
		want      []string // a part of each message, in order; none when the case passes
	}{
		{name: "properties, without the required ones", body: "{kind: a}"},
		{name: "allOf, anyOf and oneOf", body: "{all: 1, any: x, one: 1}"},
		{name: "if, then, else and dependentSchemas", body: "{when: 1, then: 1, else: 1, dependent: 1}"},
		{name: "refused behind each keyword", body: "{all: x, any: true, dependent: x, else: x, one: x, then: x, when: x}",
			want: []string{"/all ", "/any is refused by every schema that names it: must be integer; must be string",
				"/dependent ", "/else ", "/one ", "/then ", "/when "}},
		{name: "patternProperties and additionalProperties", body: "{extra: {own: x, p-a: true, other: 1}}"},
		{name: "additionalProperties leaves matched names alone", body: "{extra: {own: 1, p-a: 1, other: x}}",
			want: []string{"/extra/other ", "/extra/own ", "/extra/p-a "}},
		{name: "unevaluatedProperties", body: "{rest: {x: 1}}"},
		{name: "unevaluatedProperties refuses", body: "{rest: {x: a}}", want: []string{"/rest/x is refused"}},
		{name: "unevaluatedProperties leaves what allOf and $ref evaluate alone",
			body: "{evaluated: {all: {count: abc}, ref: {count: abc}, pattern: {count: abc}, additional: {count: abc}, unevaluated: {count: abc}}}",
			want: []string{"/additional/count is refused", "/all/count is refused", "/pattern/count is refused",
				"/ref/count is refused", "/unevaluated/count is refused"}},
		{name: "unevaluatedProperties leaves what every branch of anyOf evaluates alone", body: "{evaluated: {everyAny: {count: abc}}}",
			want: []string{"/evaluated/everyAny/count is refused"}},
		{name: "unevaluatedProperties leaves what every branch of oneOf evaluates alone", body: "{evaluated: {everyOne: {count: abc}}}",
			want: []string{"/evaluated/everyOne/count is refused"}},
		{name: "unevaluatedProperties leaves what branches evaluate through one schema alone", body: "{evaluated: {everyShared: {count: abc}}}",
			want: []string{"/evaluated/everyShared/count is refused"}},
		{name: "unevaluatedProperties leaves what then and else evaluate alone", body: "{evaluated: {everyThen: {count: abc}}}",
			want: []string{"/evaluated/everyThen/count is refused"}},
		{name: "unevaluatedProperties leaves what if and else evaluate alone", body: "{evaluated: {everyIf: {count: abc}}}",
			want: []string{"/evaluated/everyIf/count is refused"}},
		{name: "unevaluatedProperties leaves what dependentSchemas of the member evaluates alone", body: "{evaluated: {everyDependent: {count: abc}}}",
			want: []string{"/evaluated/everyDependent/count is refused"}},
		{name: "unevaluatedProperties judges what a branch of anyOf may not evaluate", body: "{evaluated: {any: {count: abc}}}"},
		{name: "unevaluatedProperties judges what a branch of oneOf may not evaluate", body: "{evaluated: {one: {count: abc}}}"},
		{name: "unevaluatedProperties judges what then evaluates without else", body: "{evaluated: {then: {count: abc}}}"},
		{name: "unevaluatedProperties judges what else does not evaluate", body: "{evaluated: {otherwise: {count: abc}}}"},
		{name: "unevaluatedProperties judges what dependentSchemas of another member evaluates", body: "{evaluated: {dependent: {count: abc}}}"},
		{name: "booleans name nothing", body: "{closed: {x: 1}, shut: {x: 1}}",
			want: []string{"/closed/x is not named", "/shut/x is not named"}},
		{name: "a schema within itself", body: "{node: {child: {child: {name: x}}}}"},
		{name: "a schema that leads back to itself", operation: "loop", body: "{looped: x}"},
		{name: "unnamed under a loop", operation: "loop", body: "{lopped: x}", want: []string{"/lopped is not named"}},
		{name: "misspelt at the second level", body: "{node: {nmae: x}}",
			want: []string{"a.yaml:2: request.body /node/nmae is not named by the schema"}},
		{name: "wrong type", body: "{title: 1}",
			want: []string{"a.yaml:2: request.body /title is refused by every schema that names it: must be string"}},
		{name: "outside an enum", body: "{kind: c}", want: []string{"must be one of the allowed values"}},
		{name: "a property that is false", body: "{none: 1}", want: []string{"/none is refused"}},
		{name: "a list is whole", body: "{tags: [{name: x}]}"},
		{name: "a list with a partial object", body: "{tags: [{}]}", want: []string{"/tags is refused by every schema that names it"}},
		{name: "every problem in order", body: "{zz: 1, title: 1, aa: 1}",
			want: []string{"/aa ", "/title ", "/zz "}},
		{name: "an empty body", body: "{}", want: []string{"request.body names no member"}},
		{name: "an empty object within", body: "{node: {child: {}}}", want: []string{"/node/child names no member"}},
		{name: "not an object", body: "[1]", want: []string{"request.body is not an object"}},
		{name: "null", body: "null", want: []string{"request.body is not an object"}},
		{name: "a huge number", body: "{rest: {x: 1e99999}}", want: []string{"/rest/x is out of range"}},
		{name: "too deep", body: "{title: " + strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth) + "}",
			want: []string{"request.body is nested too deeply"}},
		{name: "several JSON types", operation: "several", body: "{a: 1, b: 2}"},
		{name: "a type that is not JSON names nothing", operation: "several", body: "{c: 1}", want: []string{"/c is not named"}},
		{name: "any media type", operation: "any", body: "{a: 1}"},
		{name: "a JSON type without a schema", operation: "range", body: "{a: 1}", want: []string{"/a is not named"}},
		{name: "only text", operation: "text", body: "{a: 1}", want: []string{"takes no JSON body"}},
		{name: "no requestBody", operation: "none", body: "{a: 1}", want: []string{"takes no JSON body"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation := test.operation
			if operation == "" {
				operation = "body"
			}
			file := "- operation: " + operation + "\n  request: {body: " + test.body + "}\n  response: {status: 204}\n"
			problems := caseErrors(t, map[string]string{"a.yaml": file}, bodyDocument)
			if len(problems) != len(test.want) {
				t.Fatalf("got %v, want %d problems", problems, len(test.want))
			}
			for i, problem := range problems {
				if problem.Kind != ProblemInvalidCaseBody || !strings.Contains(problem.Message, test.want[i]) {
					t.Errorf("got %v, want a %s holding %q", problem, ProblemInvalidCaseBody, test.want[i])
				}
			}
		})
	}
}

func TestACaseWithARefusedBodyIsNotADuplicate(t *testing.T) {
	const wrong = "- {operation: body, request: {body: {title: 1}}, response: {status: 204}}\n"
	problems := caseErrors(t, map[string]string{"a.yaml": wrong + wrong}, bodyDocument)
	if len(problems) != 2 || problems[0].Kind != ProblemInvalidCaseBody || problems[1].Kind != ProblemInvalidCaseBody {
		t.Fatalf("got %v, want the two problems of the bodies alone", problems)
	}
}
