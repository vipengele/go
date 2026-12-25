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
	body   *requestBody                             // nil when the operation declares none
	answer map[string]map[string]*jsonschema.Schema // by status or range, then media type
}

type requestBody struct {
	required bool
	content  map[string]*jsonschema.Schema // by media type; a schema is nil when none is declared
}

// builder compiles the schemas of the operations, each in place within its document, so that a $ref
// resolves as the document writes it.
type builder struct {
	compiler *jsonschema.Compiler
	added    map[int]bool       // documents given to the compiler
	schemas  map[schemaKey]bool // schemas, parameters and content entries already judged
	compiled map[schemaKey]*jsonschema.Schema
	prepared map[*jsonschema.Schema]bool // schemas given to locateNames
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
	compiler.DefaultDraft(jsonschema.Draft2020)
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
		prepared: map[*jsonschema.Schema]bool{},
	}
	checkers := map[*operation]*checker{}
	for _, op := range operations {
		checkers[op] = &checker{
			head: op.method == http.MethodHead, params: b.parameters(op), body: b.requestBody(op), answer: b.responses(op),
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
	b.locateNames(reflect.ValueOf(schema))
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

// locateNames puts a nameRule in place of the propertyNames of each compiled schema that v leads to.
// It changes compiled schemas because a vocabulary of the compiler, the other way to an extension,
// also changes the metaschema that schemas are judged by. Going through every exported field leaves no
// list of the keywords with subschemas to keep.
func (b *builder) locateNames(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		schema, ok := v.Interface().(*jsonschema.Schema)
		if !ok {
			b.locateNames(v.Elem())
			return
		}
		if schema == nil || b.prepared[schema] {
			return
		}
		b.prepared[schema] = true
		b.locateNames(v.Elem())
		if schema.PropertyNames != nil {
			schema.Extensions = append(schema.Extensions, nameRule{schema.PropertyNames})
			schema.PropertyNames = nil
		}
	case reflect.Interface:
		b.locateNames(v.Elem())
	case reflect.Struct:
		for field, value := range v.Fields() {
			if field.IsExported() {
				b.locateNames(value)
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			b.locateNames(v.Index(i))
		}
	case reflect.Map:
		for _, value := range v.Seq2() {
			b.locateNames(value)
		}
	}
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
		mediaType, _, err := mime.ParseMediaType(key)
		if err != nil {
			mediaType = strings.ToLower(key)
		}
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
	return &requestBody{required: spec.Required, content: b.content(op, pointer, declared)}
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
		pointer, _ := locate(op.raw, responses, status)
		result[status] = b.content(op, pointer, declared)
	}
	return result
}
