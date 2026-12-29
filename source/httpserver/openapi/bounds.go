package openapi

import (
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// unbounded returns an unbounded_schema for each schema that judges what a caller of operations sends and has
//   - the type string or a pattern without a maxLength,
//   - the type array, or no type and a keyword for items, without a maxItems, or
//   - a patternProperties without a bound on the names in propertyNames.
//
// Only the keywords of the same schema count: a bound that another one states for the same value does not. The
// schemas are read from the raw document, so that they are found beside one that does not compile.
func unbounded(operations []*operation) []Problem {
	var problems []Problem
	reached := map[schemaKey]bool{}
	for _, op := range operations {
		for next := sentSchemas(op); len(next) > 0; next = next[1:] {
			at := schemaKey{op.document, next[0]}
			schema, isObject := lookup(op.raw, at.pointer).(map[string]any)
			if reached[at] || !isObject {
				continue
			}
			reached[at] = true
			for _, message := range missingBounds(schema) {
				problems = append(problems, Problem{
					Kind: ProblemUnboundedSchema, Document: at.document, Pointer: at.pointer, Message: message,
				})
			}
			next = append(next, subschemas(schema, at.pointer)...)
		}
	}
	return problems
}

// sentSchemas returns the pointers of the schemas that judge the parameters and the JSON bodies of op.
func sentSchemas(op *operation) []string {
	var pointers []string
	for _, declared := range effectiveParameters(op) {
		if schema, ok := locate(op.raw, declared.pointer, "schema"); ok {
			pointers = append(pointers, schema)
		}
	}
	if op.spec.RequestBody == nil {
		return pointers
	}
	declared := op.spec.RequestBody.Value.Content
	if len(declared) == 0 {
		return pointers
	}
	body, _ := locate(op.raw, op.pointer, "requestBody")
	content, _ := locate(op.raw, body, "content")
	for _, key := range slices.Sorted(maps.Keys(declared)) {
		if declared[key].Schema == nil {
			continue
		}
		media, _ := locate(op.raw, content, key)
		schema, _ := locate(op.raw, media, "schema")
		mediaType := mediaTypeOf(key)
		// A range whose schema states no rule takes bytes, which a bound would have it refuse.
		if isJSON(mediaType) || strings.HasSuffix(mediaType, "/*") && statesRule(op.raw, schema) {
			pointers = append(pointers, schema)
		}
	}
	return pointers
}

func missingBounds(schema map[string]any) []string {
	has := func(of any, keywords ...string) bool {
		members, _ := of.(map[string]any)
		return slices.ContainsFunc(keywords, func(keyword string) bool { _, ok := members[keyword]; return ok })
	}
	if has(schema, "enum", "const") {
		return nil
	}
	typed := func(name string) bool {
		list, _ := schema["type"].([]any)
		return schema["type"] == name || slices.Contains(list, any(name))
	}
	var missing []string
	if (typed("string") || has(schema, "pattern")) && !has(schema, "maxLength") {
		missing = append(missing, "a string a caller sends needs a maxLength, an enum or a const in the same schema")
	}
	// The work of these keywords grows with the number of items, whatever the schema says of the type.
	takesArray := typed("array") ||
		!has(schema, "type") && has(schema, "items", "prefixItems", "contains", "uniqueItems", "unevaluatedItems")
	if takesArray && !has(schema, "maxItems") && schema["items"] != false {
		missing = append(missing, "an array a caller sends needs a maxItems, an enum, a const or items: false in the same schema")
	}
	patterns, _ := schema["patternProperties"].(map[string]any)
	if len(patterns) > 0 && !has(schema["propertyNames"], "maxLength", "enum", "const") {
		missing = append(missing,
			"the names patternProperties matches need a propertyNames with a maxLength, an enum or a const in the same schema")
	}
	return missing
}

// subschemas returns the pointers of the schemas that the one at pointer has judge a value or a part of it,
// among others that lead to nothing. That of "not" is left out: it accepts no value, and a bound inside it
// would let longer values pass.
func subschemas(schema map[string]any, pointer string) []string {
	var pointers []string
	if ref, ok := schema["$ref"].(string); ok {
		target, _ := url.PathUnescape(strings.TrimPrefix(ref, "#")) // inspect refuses one that does not decode
		pointers = append(pointers, target)
	}
	for _, keyword := range []string{
		"allOf", "anyOf", "oneOf", "if", "then", "else", "prefixItems", "items", "contains", "unevaluatedItems",
		"additionalProperties", "propertyNames", "unevaluatedProperties",
	} {
		at := pointer + "/" + keyword
		list, isList := schema[keyword].([]any)
		if !isList {
			pointers = append(pointers, at)
		}
		for i := range list {
			pointers = append(pointers, at+"/"+strconv.Itoa(i))
		}
	}
	for _, keyword := range []string{"properties", "patternProperties", "dependentSchemas"} {
		named, _ := schema[keyword].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(named)) {
			pointers = append(pointers, pointer+"/"+keyword+"/"+escapePointer(name))
		}
	}
	return pointers
}
