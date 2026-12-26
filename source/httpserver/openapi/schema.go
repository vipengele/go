package openapi

import (
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// checker holds what the requests and responses of one operation are checked against.
type checker struct {
	head   bool                                     // the operation is declared as HEAD
	params []*parameter                             // in declaration order
	keys   map[string]bool                          // the query parameters that carry a credential
	body   *requestBody                             // nil when the operation declares none
	answer map[string]map[string]*jsonschema.Schema // by status or range, then media type
}

type requestBody struct {
	required bool
	content  map[string]*jsonschema.Schema // by media type; a schema is nil when none is declared
	ruled    map[string]bool               // the ranges of content whose schema states a rule
}

// builder compiles the schemas of the operations, each in place within its document, so that a $ref
// resolves as the document writes it.
type builder struct {
	compiler *jsonschema.Compiler
	added    map[int]bool       // documents given to the compiler
	schemas  map[schemaKey]bool // schemas, parameters and content entries already judged
	compiled map[schemaKey]*jsonschema.Schema
	prepared map[*jsonschema.Schema]bool // schemas given to prepare
	judges   *judges
	problems []Problem
}

type schemaKey struct {
	document int
	pointer  string
}

// compile returns the checker of each operation and every schema and parameter that cannot be served.
// The checkers may be used only when there is no problem.
func compile(operations []*operation) (map[*operation]*checker, []Problem) {
	compiling := true
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020) // [lydite:exclude_from_mutation][the library's own default is its latest draft, which is 2020-12, so the call only keeps a later version of the library from changing it]
	compiler.AssertFormat()
	compiler.UseLoader(jsonschema.SchemeURLLoader{}) // nothing is loaded from a file or a network
	// The formats that are annotations only. The others the library knows are asserted.
	for _, name := range []string{
		"duration", "period", "json-pointer", "relative-json-pointer", "iri", "iri-reference",
		"uri-reference", "uri-template", "semver",
	} {
		compiler.RegisterFormat(&jsonschema.Format{Name: name, Validate: func(any) error { return nil }})
	}
	// The format "regex" cannot be registered over: the library asks this engine to judge the value.
	// Once the patterns are compiled the engine accepts everything, which leaves it an annotation.
	compiler.UseRegexpEngine(func(pattern string) (jsonschema.Regexp, error) {
		if !compiling {
			return nil, nil
		}
		return regexp.Compile(pattern)
	})

	b := &builder{
		compiler: compiler, added: map[int]bool{},
		schemas: map[schemaKey]bool{}, compiled: map[schemaKey]*jsonschema.Schema{},
		prepared: map[*jsonschema.Schema]bool{}, judges: &judges{},
	}
	checkers := map[*operation]*checker{}
	for _, op := range operations {
		checkers[op] = &checker{
			head: op.method == http.MethodHead, params: b.parameters(op), keys: queryCredentials(op.doc, op.spec),
			body: b.requestBody(op), answer: b.responses(op),
		}
	}
	compiling = false
	return checkers, b.problems
}

// schema compiles the schema at pointer of the document of op, reporting a failure once.
func (b *builder) schema(op *operation, pointer string) *jsonschema.Schema {
	key := schemaKey{op.document, pointer}
	if b.schemas[key] {
		return b.compiled[key]
	}
	b.schemas[key] = true
	resource := "openapi://document/" + strconv.Itoa(op.document)
	if !b.added[op.document] {
		b.added[op.document] = true
		if err := b.compiler.AddResource(resource, op.raw); err != nil {
			b.report(ProblemInvalidSchema, op, "", err.Error())
		}
	}
	tokens := strings.Split(pointer, "/")
	for i, token := range tokens {
		tokens[i] = url.PathEscape(token)
	}
	schema, err := b.compiler.Compile(resource + "#" + strings.Join(tokens, "/"))
	if err != nil {
		b.report(ProblemInvalidSchema, op, pointer, err.Error())
		return nil
	}
	b.prepare(reflect.ValueOf(schema))
	schema.Extensions = append(schema.Extensions, b.judges)
	b.compiled[key] = schema
	return schema
}

// nameRule judges the property names of an object in place of the library, whose own error for a
// refused name has a location that later locations overwrite.
type nameRule struct{ names *jsonschema.Schema }

// Validate implements jsonschema.SchemaExt. It reports an object once, however many names are refused.
func (n nameRule) Validate(ctx *jsonschema.ValidatorContext, value any) {
	object, _ := value.(map[string]any)
	for name := range object {
		if n.names.Validate(name) != nil {
			ctx.AddError(&kind.PropertyNames{}) // AddError copies the location
			return
		}
	}
}

// prepare puts a nameRule in place of the propertyNames of each compiled schema that v leads to, an
// allowedRule in place of its const and enum, and the judge of each schema that applies to a member or an element in place of that schema. The library
// judges every element of an array and keeps an error for each branch of an anyOf that refuses one, even
// for a verdict alone: a judge leaves one small error for the whole element.
//
// It changes compiled schemas because a vocabulary of the compiler, the other way to an extension,
// also changes the metaschema that schemas are judged by. Going through every exported field leaves no
// list of the keywords with subschemas to keep.
func (b *builder) prepare(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		schema, ok := v.Interface().(*jsonschema.Schema)
		// Another pointer leads to no schema: only that of a $dynamicRef could, and no document with one is loaded.
		if !ok || schema == nil || b.prepared[schema] {
			return
		}
		b.prepared[schema] = true
		b.prepare(v.Elem())
		if schema.Const != nil {
			schema.Extensions = append(schema.Extensions, allowOnly([]any{*schema.Const}, &kind.Const{Want: *schema.Const}))
			schema.Const = nil
		}
		if schema.Enum != nil {
			schema.Extensions = append(schema.Extensions, allowOnly(schema.Enum.Values, &kind.Enum{Want: schema.Enum.Values}))
			schema.Enum = nil
		}
		if schema.PropertyNames != nil {
			schema.Extensions = append(schema.Extensions, nameRule{schema.PropertyNames})
			schema.PropertyNames = nil
		}
		replaceMembers(schema, judgeOf)
		schema.Contains = replaceOne(schema.Contains, judgeOf)
	case reflect.Interface:
		b.prepare(v.Elem())
	case reflect.Struct:
		for field, value := range v.Fields() {
			if field.IsExported() {
				b.prepare(value)
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			b.prepare(v.Index(i))
		}
	case reflect.Map:
		for _, value := range v.Seq2() {
			b.prepare(value)
		}
	}
}

// judgeOf returns a schema that accepts the same values as schema and whose errors hold no location: the
// library evaluates an "if" for its verdict alone. It remembers nothing, so a body is judged through a judge
// instead. It must not reach a $recursiveRef or $dynamicRef, which the library follows through a field of
// every schema around it that only its compiler sets; no document that holds one is loaded.
func judgeOf(schema *jsonschema.Schema) *jsonschema.Schema {
	// The library cuts the location of a schema off that of one applied within it.
	return &jsonschema.Schema{Location: schema.Location, If: schema, Else: &jsonschema.Schema{Bool: new(false)}}
}

type replacement = func(*jsonschema.Schema) *jsonschema.Schema

// replaceMembers replaces the schemas that must accept the members or elements of a value. Those of
// "contains" may refuse one, so that keyword is not among them.
func replaceMembers(schema *jsonschema.Schema, replace replacement) {
	schema.Properties = replaceValues(schema.Properties, replace)
	schema.PatternProperties = replaceValues(schema.PatternProperties, replace)
	schema.AdditionalProperties = replaceAny(schema.AdditionalProperties, replace)
	schema.UnevaluatedProperties = replaceOne(schema.UnevaluatedProperties, replace)
	schema.PrefixItems = replaceEach(schema.PrefixItems, replace)
	schema.Items2020 = replaceOne(schema.Items2020, replace)
	schema.Items = replaceAny(schema.Items, replace)
	schema.AdditionalItems = replaceAny(schema.AdditionalItems, replace)
	schema.UnevaluatedItems = replaceOne(schema.UnevaluatedItems, replace)
}

// replaceInPlace replaces the schemas that a value must itself accept, and whose failures are its own.
// Those of "anyOf" and "oneOf" may refuse it.
func replaceInPlace(schema *jsonschema.Schema, replace replacement) {
	schema.Ref = replaceOne(schema.Ref, replace)
	schema.Then = replaceOne(schema.Then, replace)
	schema.Else = replaceOne(schema.Else, replace)
	schema.AllOf = replaceEach(schema.AllOf, replace)
	schema.DependentSchemas = replaceValues(schema.DependentSchemas, replace)
	schema.Dependencies = replaceValues(schema.Dependencies, func(v any) any { return replaceAny(v, replace) })
}

func replaceOne(schema *jsonschema.Schema, replace replacement) *jsonschema.Schema {
	if schema == nil {
		return nil
	}
	return replace(schema)
}

func replaceEach(schemas []*jsonschema.Schema, replace replacement) []*jsonschema.Schema {
	replaced := make([]*jsonschema.Schema, len(schemas))
	for i, schema := range schemas {
		replaced[i] = replace(schema)
	}
	return replaced
}

func replaceValues[K comparable, V any](values map[K]V, replace func(V) V) map[K]V {
	replaced := make(map[K]V, len(values))
	for key, value := range values {
		replaced[key] = replace(value)
	}
	return replaced
}

// replaceAny replaces the schemas of a keyword that can hold something else.
func replaceAny(value any, replace replacement) any {
	switch value := value.(type) {
	case *jsonschema.Schema:
		return replace(value)
	case []*jsonschema.Schema:
		return replaceEach(value, replace)
	}
	return value
}

func (b *builder) report(kind ProblemKind, op *operation, pointer, message string) {
	b.problems = append(b.problems, Problem{Kind: kind, Document: op.document, Pointer: pointer, Message: message})
}

// content compiles the schemas of the content map of the object at pointer. The result is keyed by
// media type, without parameters and in lower case, so two entries of one media type are a problem.
func (b *builder) content(op *operation, pointer string, declared map[string]bool) map[string]*jsonschema.Schema {
	result := map[string]*jsonschema.Schema{}
	if len(declared) == 0 {
		return result
	}
	content, _ := locate(op.raw, pointer, "content")
	keys := map[string]string{} // the declared key of each media type
	for _, key := range slices.Sorted(maps.Keys(declared)) {
		mediaType := mediaTypeOf(key)
		media, _ := locate(op.raw, content, key)
		if first, ok := keys[mediaType]; !ok {
			keys[mediaType] = key
		} else if at := (schemaKey{op.document, media}); !b.schemas[at] {
			b.schemas[at] = true
			b.report(ProblemInvalidDocument, op, media,
				"content keys "+strconv.Quote(first)+" and "+strconv.Quote(key)+" are the same media type")
		}
		var schema *jsonschema.Schema
		if declared[key] {
			at, _ := locate(op.raw, media, "schema")
			schema = b.schema(op, at)
		}
		result[mediaType] = schema
	}
	return result
}

// mediaTypeOf returns the media type of a content key, without parameters and in lower case.
func mediaTypeOf(key string) string {
	mediaType, _, err := mime.ParseMediaType(key)
	if err != nil {
		return strings.ToLower(key)
	}
	return mediaType
}

func (b *builder) requestBody(op *operation) *requestBody {
	if op.spec.RequestBody == nil {
		return nil
	}
	spec := op.spec.RequestBody.Value
	declared := map[string]bool{}
	for key, media := range spec.Content {
		declared[key] = media.Schema != nil
	}
	pointer, _ := locate(op.raw, op.pointer, "requestBody")
	body := &requestBody{required: spec.Required, content: b.content(op, pointer, declared), ruled: map[string]bool{}}
	for key, hasSchema := range declared {
		if mediaType := mediaTypeOf(key); hasSchema && strings.HasSuffix(mediaType, "/*") {
			content, _ := locate(op.raw, pointer, "content")
			media, _ := locate(op.raw, content, key)
			schema, _ := locate(op.raw, media, "schema")
			body.ruled[mediaType] = statesRule(op.raw, schema)
		}
	}
	return body
}

// statesRule reports whether the schema at pointer, or one its $ref leads to, holds more than
// annotations and what describes raw bytes. A keyword not listed here is a rule, and so is a cycle.
func statesRule(raw any, pointer string) bool {
	for seen := map[string]bool{}; !seen[pointer]; {
		seen[pointer] = true
		schema := lookup(raw, pointer)
		members, ok := schema.(map[string]any)
		if !ok {
			return schema != true
		}
		for key, value := range members {
			switch key {
			case "type":
				if value != "string" {
					return true
				}
			case "format":
				if value != "binary" {
					return true
				}
			case "$ref", "contentMediaType", "contentEncoding", "title", "description", "example", "examples",
				"default", "deprecated", "readOnly", "writeOnly", "$comment", "externalDocs", "xml":
			default:
				if !strings.HasPrefix(key, "x-") {
					return true
				}
			}
		}
		ref, ok := members["$ref"].(string)
		if !ok {
			return false
		}
		target, err := url.PathUnescape(strings.TrimPrefix(ref, "#"))
		if err != nil {
			return true
		}
		pointer = target
	}
	return true
}

// statusKey reports whether a response can be declared under key. One under any other is never found.
func statusKey(key string) bool {
	return key == "default" || len(key) == 3 && '1' <= key[0] && key[0] <= '5' &&
		(key[1:] == "XX" || strings.Trim(key[1:], "0123456789") == "")
}

func (b *builder) responses(op *operation) map[string]map[string]*jsonschema.Schema {
	result := map[string]map[string]*jsonschema.Schema{}
	if op.spec.Responses == nil {
		return result
	}
	specs := op.spec.Responses.Map()
	if len(specs) == 0 {
		return result
	}
	responses, _ := locate(op.raw, op.pointer, "responses")
	for _, status := range slices.Sorted(maps.Keys(specs)) {
		declared := map[string]bool{}
		for key, media := range specs[status].Value.Content {
			declared[key] = media.Schema != nil
		}
		if at := (schemaKey{op.document, responses + "/" + escapePointer(status)}); !statusKey(status) && !b.schemas[at] {
			b.schemas[at] = true
			b.report(ProblemInvalidDocument, op, at.pointer,
				"response key "+strconv.Quote(status)+` is not a status from 100 to 599, a range from "1XX" to "5XX", or "default"`)
		}
		pointer, _ := locate(op.raw, responses, status)
		result[status] = b.content(op, pointer, declared)
	}
	return result
}
