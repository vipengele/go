package openapi

import (
	"fmt"
	"strings"
	"testing"
)

const bodyDocument = `{
  "openapi": "3.1.0", "info": {"title": "t", "version": "1"},
  "components": {"schemas": {
    "Node": {"type": "object", "required": ["name"], "properties": {
      "name": {"type": "string"}, "child": {"$ref": "#/components/schemas/Node"}}},
    "Never": {"allOf": [false]},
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
          "code": {"type": "string", "minLength": 3, "pattern": "^[0-9]+$"},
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
            "everyDependent": {"dependentSchemas": {"count": {"properties": {"count": {"type": "integer"}}}}, "unevaluatedProperties": {"type": "string"}},
            "falseElse": {"if": {"required": ["other"]}, "then": {"properties": {"count": {"type": "integer"}}}, "else": false, "unevaluatedProperties": {"type": "string"}},
            "falseThen": {"if": {"required": ["other"]}, "then": false, "else": {"properties": {"count": {"type": "integer"}}}, "unevaluatedProperties": {"type": "string"}},
            "falseAny": {"anyOf": [false, {"properties": {"count": {"type": "integer"}}}], "unevaluatedProperties": {"type": "string"}},
            "falseOne": {"oneOf": [{"properties": {"count": {"type": "integer"}}}, false], "unevaluatedProperties": {"type": "string"}},
            "falseRef": {"anyOf": [{"$ref": "#/components/schemas/Never"}, {"properties": {"count": {"type": "integer"}}}], "unevaluatedProperties": {"type": "string"}},
            "nullAny": {"anyOf": [{"type": "null"}, {"properties": {"count": {"type": "integer"}}}], "unevaluatedProperties": {"type": "string"}},
            "refusedAny": {"anyOf": [{"properties": {"count": {"type": "boolean"}}}, {"additionalProperties": false}, {}], "unevaluatedProperties": {"type": "integer"}}
          }},
          "either": {"type": "object", "properties": {
            "free": {"type": "object", "anyOf": [{"additionalProperties": true}, {}], "unevaluatedProperties": {"type": "integer"}},
            "freeKind": {"type": "object", "anyOf": [{"additionalProperties": true, "required": ["kind"]}, {}],
              "unevaluatedProperties": {"type": "integer"}},
            "within": {"anyOf": [{"properties": {"in": {"type": "object"}}}, {}],
              "unevaluatedProperties": {"properties": {"count": {"type": "integer"}}}},
            "withinKind": {"anyOf": [{"properties": {"in": {"type": "object"}}, "required": ["kind"]}, {}],
              "unevaluatedProperties": {"properties": {"count": {"type": "integer"}}}},
            "refused": {"anyOf": [{"properties": {"in": {"type": "string"}}}, {}],
              "unevaluatedProperties": {"properties": {"count": {"type": "integer"}}}},
            "always": {"allOf": [{"additionalProperties": true}], "unevaluatedProperties": {"type": "integer"}},
            "not": {"not": {"properties": {"count": {"type": "integer"}}}}
          }},
          "alone": {"type": "object", "properties": {
            "free": {"anyOf": [{"properties": {"count": {"type": "integer"}}}, {}]},
            "both": {"allOf": [{"properties": {"count": {"type": "integer"}}}, {"properties": {"count": {"type": "string"}}}]},
            "shut": {"allOf": [{"properties": {"count": {"type": "integer"}}}, {"additionalProperties": false}]},
            "within": {"allOf": [{"properties": {"in": {"properties": {"count": {"type": "integer"}}}}},
              {"properties": {"in": {"additionalProperties": {"type": "string"}}}}]}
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
    "/merge": {"post": {"operationId": "merge", "responses": {"204": {"description": "d"}},
      "requestBody": {"content": {"application/json": {"schema": {"properties": {"a": {"type": "string"}}}},
        "application/merge-patch+json": {}}}}},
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
		want      []string // a part of each message and the line break after it, in order; none when the case passes
	}{
		{name: "properties, without the required ones", body: "{kind: a}"},
		{name: "allOf, anyOf and oneOf", body: "{all: 1, any: x, one: 1}"},
		{name: "if, then, else and dependentSchemas", body: "{when: 1, then: 1, else: 1, dependent: 1}"},
		{name: "refused behind each keyword", body: "{all: x, any: true, dependent: x, one: x}",
			want: []string{"/all ", "/any is refused by the schema: must be integer; must be string", "/dependent ", "/one "}},
		{name: "if, then and else refuse only where they apply", body: "{else: x, then: x, when: x}"},
		{name: "a branch that names nothing accepts", body: "{alone: {free: {count: abc}}}"},
		{name: "allOf branches that accept no common value", body: "{alone: {both: {count: 1}}}",
			want: []string{"/alone/both/count is refused by the schema: must be string"}},
		{name: "an allOf branch without the member that allows no other", body: "{alone: {shut: {count: 1}}}",
			want: []string{"/alone/shut/count is refused by the schema: is not allowed"}},
		{name: "allOf branches that accept no common value further in", body: "{alone: {within: {in: {count: 1}}}}",
			want: []string{"/alone/within/in/count is refused by the schema: must be string"}},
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
		{name: "unevaluatedProperties does not judge for an else that is false", body: "{evaluated: {falseElse: {count: abc}}}",
			want: []string{"/evaluated/falseElse/count is refused by the schema: must be integer"}},
		{name: "unevaluatedProperties does not judge for a then that is false", body: "{evaluated: {falseThen: {count: abc}}}",
			want: []string{"/evaluated/falseThen/count is refused by the schema: must be integer"}},
		{name: "unevaluatedProperties does not judge for a branch of anyOf that is false", body: "{evaluated: {falseAny: {count: abc}}}",
			want: []string{"/evaluated/falseAny/count is refused by the schema: must be integer"}},
		{name: "unevaluatedProperties does not judge for a branch of oneOf that is false", body: "{evaluated: {falseOne: {count: abc}}}",
			want: []string{"/evaluated/falseOne/count is refused by the schema: must be integer"}},
		{name: "unevaluatedProperties does not judge for a branch that leads to false", body: "{evaluated: {falseRef: {count: abc}}}",
			want: []string{"/evaluated/falseRef/count is refused by the schema: must be integer"}},
		{name: "unevaluatedProperties does not judge for a branch that takes no object", body: "{evaluated: {nullAny: {count: abc}}}",
			want: []string{"/evaluated/nullAny/count is refused by the schema: must be integer"}},
		{name: "unevaluatedProperties judges for the branch that accepts", body: "{evaluated: {refusedAny: {count: 1}}}"},
		{name: "unevaluatedProperties judges what a branch of anyOf may not evaluate", body: "{evaluated: {any: {count: abc}}}"},
		{name: "unevaluatedProperties judges what a branch of oneOf may not evaluate", body: "{evaluated: {one: {count: abc}}}"},
		{name: "unevaluatedProperties judges what then evaluates without else", body: "{evaluated: {then: {count: abc}}}"},
		{name: "unevaluatedProperties judges what else does not evaluate", body: "{evaluated: {otherwise: {count: abc}}}"},
		{name: "unevaluatedProperties judges what dependentSchemas of another member evaluates", body: "{evaluated: {dependent: {count: abc}}}"},
		{name: "unevaluatedProperties names what a boolean of a branch may evaluate", body: "{either: {free: {x: 1}, freeKind: {x: 1}}}"},
		{name: "unevaluatedProperties names within what a branch may evaluate",
			body: "{either: {within: {in: {count: 1}}, withinKind: {in: {count: 1}}}}"},
		{name: "unevaluatedProperties names within what a branch refuses", body: "{either: {refused: {in: {count: 1}}}}"},
		{name: "unevaluatedProperties names nothing its own schema does not",
			body: "{either: {within: {in: {cuont: 1}}, withinKind: {in: {cuont: 1}}}}",
			want: []string{"/either/within/in/cuont is not named", "/either/withinKind/in/cuont is not named"}},
		{name: "unevaluatedProperties names but does not judge what a boolean always evaluates", body: "{either: {always: {x: abc}}}"},
		{name: "not names and does not judge", body: "{either: {not: {count: abc}}}"},
		{name: "booleans name nothing", body: "{closed: {x: 1}, shut: {x: 1}}",
			want: []string{"/closed/x is not named", "/shut/x is not named"}},
		{name: "a schema within itself", body: "{node: {child: {child: {name: x}}}}"},
		{name: "a schema that leads back to itself", operation: "loop", body: "{looped: x}"},
		{name: "unnamed under a loop", operation: "loop", body: "{lopped: x}", want: []string{"/lopped is not named"}},
		{name: "misspelt at the second level", body: "{node: {nmae: x}}",
			want: []string{"a.yaml:2: request.body /node/nmae is not named by the schema"}},
		{name: "wrong type", body: "{title: 1}",
			want: []string{"a.yaml:2: request.body /title is refused by the schema: must be string"}},
		{name: "outside an enum", body: "{kind: c}", want: []string{"must be one of the allowed values"}},
		{name: "two rules of one schema", body: "{code: ab}", want: []string{"/code is refused by the schema: does not match the required pattern; must have at least 3 characters\n"}},
		{name: "a property that is false", body: "{none: 1}", want: []string{"/none is refused"}},
		{name: "a list is whole", body: "{tags: [{name: x}]}"},
		{name: "a list with a partial object", body: "{tags: [{}]}", want: []string{"/tags is refused by the schema\n"}},
		{name: "a list in an object", body: "{extra: {list: [1]}}", want: []string{"/extra/list is refused by the schema\n"}},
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
		{name: "a JSON type without a schema accepts what another refuses", operation: "merge", body: "{a: 1}"},
		{name: "a JSON type without a schema accepts a null another refuses", operation: "merge", body: "{a: null}"},
		{name: "a JSON type without a schema names nothing beside another", operation: "merge", body: "{b: 1}",
			want: []string{"/b is not named"}},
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
				if problem.Kind != ProblemInvalidCaseBody || !strings.Contains(problem.Message+"\n", test.want[i]) {
					t.Errorf("got %v, want a %s holding %q", problem, ProblemInvalidCaseBody, test.want[i])
				}
			}
		})
	}
}

// Each layer leads to the next one twice, so a check that goes along every path does not end.
func TestLoadCasesChecksASchemaOnceHoweverManyLeadToIt(t *testing.T) {
	const layers = 40
	schemas := `"S0": {"properties": {"count": {"type": "integer"}}}`
	for i := range layers {
		schemas += strings.ReplaceAll(fmt.Sprintf(`, "S%d": {"allOf": [REF, REF]}`, i+1), "REF",
			fmt.Sprintf(`{"$ref": "#/components/schemas/S%d"}`, i))
	}
	document := fmt.Sprintf(`{"openapi": "3.1.0", "info": {"title": "t", "version": "1"}, "components": {"schemas": {%s}},
		"paths": {"/body": {"post": {"operationId": "body", "responses": {"204": {"description": "d"}},
			"requestBody": {"content": {"application/json": {"schema": {
				"$ref": "#/components/schemas/S%d", "unevaluatedProperties": {"type": "string"}}}}}}}}}`, schemas, layers)
	const file = "- {operation: body, request: {body: {count: abc, other: abc}}, response: {status: 204}}\n"
	problems := caseErrors(t, map[string]string{"a.yaml": file}, document)
	if len(problems) != 1 || !strings.Contains(problems[0].Message, "/count is refused by the schema: must be integer") {
		t.Fatalf("got %v, want the problem of count alone", problems)
	}
}

// A schema leads to the children of a Node along several paths at each level, so a check that judges a list anew
// along each path does not end.
func TestLoadCasesJudgesANestedListOnceHoweverManyPathsLeadToIt(t *testing.T) {
	const levels = 40 // each is an object and a list, so the body stays within maxDepth
	const twice = `"Node": {"allOf": [{"$ref": "#/components/schemas/Base"}, {"$ref": "#/components/schemas/Named"}]},
		"Base": {"properties": {"children": {"type": "array", "items": {"$ref": "#/components/schemas/Node"}}}},
		"Named": {"properties": {"name": {"type": "string"},
			"children": {"type": "array", "items": {"$ref": "#/components/schemas/Node"}}}}`
	var variants, tagged []string
	for _, tag := range []string{"a", "b", "c", "d", "e", "f"} {
		variants = append(variants, fmt.Sprintf(`{"$ref": "#/components/schemas/%s"}`, tag))
		tagged = append(tagged, fmt.Sprintf(`"%s": {"type": "object", "required": ["type"], "properties": {
			"children": {"type": "array", "items": {"$ref": "#/components/schemas/Node"}}, "type": {"const": "%[1]s"}}}`, tag))
	}
	oneOf := fmt.Sprintf(`"Node": {"oneOf": [%s]}, %s`, strings.Join(variants, ", "), strings.Join(tagged, ", "))
	tests := []struct {
		name, schemas, node, leaf string
		want                      []string
	}{
		{name: "allOf with a right leaf", schemas: twice, node: "{children: [%s]}", leaf: "{name: abc}"},
		{name: "allOf with a wrong leaf", schemas: twice, node: "{children: [%s]}", leaf: "{name: 1}",
			want: []string{"/children is refused by the schema"}},
		{name: "tagged oneOf with a right leaf", schemas: oneOf, node: "{children: [%s], type: f}", leaf: "{type: f}"},
		{name: "tagged oneOf with a wrong leaf", schemas: oneOf, node: "{children: [%s], type: f}", leaf: "{type: g}",
			want: []string{"/children is refused by the schema"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document := fmt.Sprintf(`{"openapi": "3.1.0", "info": {"title": "t", "version": "1"}, "components": {"schemas": {%s}},
				"paths": {"/body": {"post": {"operationId": "body", "responses": {"204": {"description": "d"}},
					"requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Node"}}}}}}}}`, test.schemas)
			body := test.leaf
			for range levels {
				body = fmt.Sprintf(test.node, body)
			}
			file := "- {operation: body, request: {body: " + body + "}, response: {status: 204}}\n"
			problems := caseErrors(t, map[string]string{"a.yaml": file}, document)
			if len(problems) != len(test.want) {
				t.Fatalf("got %v, want %d problems", problems, len(test.want))
			}
			for i, problem := range problems {
				if !strings.HasSuffix(problem.Message, test.want[i]) {
					t.Errorf("got %v, want it to end in %q", problem, test.want[i])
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
