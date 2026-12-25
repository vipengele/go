package openapi

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// parameter is one effective parameter of an operation.
type parameter struct {
	name, in string
	required bool
	explode  bool
	array    bool
	// Of a value, or of each item of an array past the positions of prefix.
	conversion
	prefix []conversion // of the items of an array, by the position prefixItems gives a schema
	schema *jsonschema.Schema
}

// conversion holds the types a value may convert to.
type conversion struct {
	integer, number, boolean, text bool
}

func conversionTo(types map[string]bool) conversion {
	return conversion{types["integer"], types["number"], types["boolean"], types["string"]}
}

// parameters returns the parameters of the path item, each replaced by the one of the operation with
// its name and place, followed by the operation's others.
func (b *builder) parameters(op *operation) []*parameter {
	type declared struct {
		spec    *openapi3.Parameter
		pointer string
	}
	var effective []declared
	index := map[string]int{}
	add := func(owner string, list openapi3.Parameters) {
		if len(list) == 0 {
			return
		}
		pointer, _ := locate(op.raw, owner, "parameters")
		for i, ref := range list {
			spec := ref.Value
			name := spec.Name
			if spec.In == openapi3.ParameterInHeader {
				name = http.CanonicalHeaderKey(name)
				if name == "Accept" || name == "Content-Type" || name == "Authorization" {
					continue
				}
			}
			entry := declared{spec, pointer + "/" + strconv.Itoa(i)}
			key := spec.In + " " + name
			if at, ok := index[key]; ok {
				effective[at] = entry
				continue
			}
			index[key] = len(effective)
			effective = append(effective, entry)
		}
	}
	add("/paths/"+escapePointer(op.template.path), op.item.Parameters)
	add(op.pointer, op.spec.Parameters)

	var result []*parameter
	for _, entry := range effective {
		if p := b.parameter(op, entry.spec, entry.pointer); p != nil {
			result = append(result, p)
		}
	}
	return result
}

// parameter returns nil when the parameter is serialised in an unsupported way.
func (b *builder) parameter(op *operation, spec *openapi3.Parameter, pointer string) *parameter {
	unsupported := func(message string) *parameter {
		key := schemaKey{op.document, pointer}
		if !b.schemas[key] {
			b.schemas[key] = true
			b.report(ProblemUnsupportedStyle, op, pointer, "parameter "+spec.Name+" "+message)
		}
		return nil
	}
	style := "simple"
	if spec.In == openapi3.ParameterInQuery || spec.In == openapi3.ParameterInCookie {
		style = "form"
	}
	switch {
	case len(spec.Content) > 0:
		return unsupported("uses content")
	case spec.Style != "" && spec.Style != style:
		return unsupported("has the style " + spec.Style)
	}

	at, _ := locate(op.raw, pointer, "schema")
	types, nodes := typesOf(op.raw, lookup(op.raw, at))
	p := &parameter{
		name: spec.Name, in: spec.In, required: spec.Required,
		explode: style == "form", array: types["array"],
	}
	if spec.Explode != nil {
		p.explode = *spec.Explode
	}
	object := types["object"]
	if p.array {
		positions := 0
		for _, node := range nodes {
			prefix, _ := node["prefixItems"].([]any)
			positions = max(positions, len(prefix))
		}
		itemTypes := func(i int) map[string]bool {
			types, _ := typesOf(op.raw, itemsAt(nodes, i)...)
			object = object || types["object"] || types["array"]
			return types
		}
		for i := range positions {
			p.prefix = append(p.prefix, conversionTo(itemTypes(i)))
		}
		types = itemTypes(positions)
	}
	if object {
		return unsupported("has an object or nested array value")
	}
	p.conversion = conversionTo(types)
	p.schema = b.schema(op, at)
	return p
}

// typesOf returns the types the schemas name, themselves or through a local $ref, allOf, anyOf and
// oneOf, and every schema object so reached. null is left out, since the text of a parameter is never
// null. Where none names a type, it returns the types they imply: those of the numbers, booleans and
// strings of enum and const, and number for a numeric keyword.
func typesOf(raw any, schemas ...any) (types map[string]bool, nodes []map[string]any) {
	types = map[string]bool{}
	implied := map[string]bool{}
	imply := func(value any) {
		switch value := value.(type) {
		case json.Number:
			if _, _, whole := parseInteger(value.String()); whole {
				implied["integer"] = true
			} else {
				implied["number"] = true
			}
		case bool:
			implied["boolean"] = true
		case string:
			implied["string"] = true
		}
	}
	followed := map[string]bool{}
	var walk func(any)
	walk = func(node any) {
		object, _ := node.(map[string]any)
		nodes = append(nodes, object)
		switch declared := object["type"].(type) {
		case string:
			types[declared] = true
		case []any:
			for _, name := range declared {
				if name, ok := name.(string); ok {
					types[name] = true
				}
			}
		}
		values, _ := object["enum"].([]any)
		for _, value := range values {
			imply(value)
		}
		imply(object["const"])
		for _, keyword := range []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf"} {
			if _, ok := object[keyword]; ok {
				implied["number"] = true
			}
		}
		for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
			branches, _ := object[keyword].([]any)
			for _, branch := range branches {
				walk(branch)
			}
		}
		ref, _ := object["$ref"].(string)
		if target, err := url.PathUnescape(ref); err == nil && strings.HasPrefix(target, "#/") && !followed[target] {
			followed[target] = true
			walk(lookup(raw, target[1:]))
		}
	}
	for _, schema := range schemas {
		walk(schema)
	}
	delete(types, "null")
	if len(types) == 0 {
		return implied, nodes
	}
	return types, nodes
}

// itemsAt returns the schemas the nodes give the item at position i of an array: of each, its
// prefixItems at i, or its items where prefixItems ends before i.
func itemsAt(nodes []map[string]any, i int) []any {
	var schemas []any
	for _, node := range nodes {
		if prefix, _ := node["prefixItems"].([]any); i < len(prefix) {
			schemas = append(schemas, prefix[i])
		} else if items, ok := node["items"]; ok {
			schemas = append(schemas, items)
		}
	}
	return schemas
}

// convert returns text as the first of integer, number and boolean that the schema names, or implies
// where it names no type (see typesOf), and that it is written as, and as a string otherwise, for the
// schema to judge. A string is therefore converted even where the schema also allows strings. Numbers
// follow the grammar of JSON. An integer outside int64 fails unless the schema also allows a number or
// a string.
func (c conversion) convert(text string) (any, error) {
	if (c.integer || c.number) && isNumber(text) {
		if c.integer {
			value, fits, whole := parseInteger(text)
			switch {
			case fits:
				return value, nil
			case whole && !c.number && !c.text:
				return nil, errors.New("is out of range")
			}
		}
		if c.number {
			if value, err := strconv.ParseFloat(text, 64); err == nil {
				return value, nil
			}
		}
	}
	if c.boolean && (text == "true" || text == "false") {
		return text == "true", nil
	}
	return text, nil
}

// isNumber reports whether text is a JSON number, with nothing around it.
func isNumber(text string) bool {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	return text != "" && (text[0] == '-' || digit(text[0])) && digit(text[len(text)-1]) && json.Valid([]byte(text))
}

// parseInteger reads a JSON number. whole reports that it has no fraction, and fits that it is also
// within int64.
func parseInteger(text string) (value int64, fits, whole bool) {
	value, err := strconv.ParseInt(text, 10, 64)
	if err == nil {
		return value, true, true
	}
	if !strings.ContainsAny(text, ".eE") {
		return 0, false, true
	}
	float, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0, false, true // too large for a float64
	}
	if float != math.Trunc(float) {
		return 0, false, false
	}
	if float < math.MinInt64 || float >= math.MaxInt64 {
		return 0, false, true
	}
	return int64(float), true, true
}
