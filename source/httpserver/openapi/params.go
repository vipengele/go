package openapi

import (
	"encoding/json"
	"errors"
	"iter"
	"maps"
	"math"
	"math/big"
	"net/http"
	"slices"
	"strconv"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// parameter is one effective parameter of an operation.
type parameter struct {
	name, in string
	required bool
	explode  bool
	array    bool
	single   position           // of a value, or of the only item of an array, which the schema may allow as a value
	arrays   [][]position       // the ways to read an array, in order; the last position of each is for every later item
	judge    *jsonschema.Schema // judgeOf the schema
	schema   *jsonschema.Schema
}

// position is a place for a text. It offers the readings of the text by the types its schemas name or
// imply, and accepts one that all of them do.
type position struct {
	named, implied kinds
	judges         []*jsonschema.Schema // each made by judgeOf
}

// kinds is a set of the types of a schema.
type kinds uint8

const (
	integerKind kinds = 1 << iota
	numberKind
	booleanKind
	stringKind
	arrayKind
	objectKind
)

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
		pointer, _ := locateInItem(op.raw, owner, "parameters")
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
	schema := b.schema(op, at)
	if schema == nil {
		return nil
	}
	p := &parameter{
		name: spec.Name, in: spec.In, required: spec.Required,
		explode: style == "form", judge: judgeOf(schema), schema: schema,
	}
	if spec.Explode != nil {
		p.explode = *spec.Explode
	}
	p.single = positionOf([]*jsonschema.Schema{p.judge})
	p.array = p.single.named&arrayKind != 0
	object := p.single.named&objectKind != 0
	if p.array {
		ways := waysOf(schema, nil)
		if len(ways) == 0 {
			ways = [][]*jsonschema.Schema{nil} // the schema refuses every array
		}
		for _, way := range ways {
			p.arrays = append(p.arrays, positionsOf(way))
		}
		if len(p.arrays) > maxArrays {
			return unsupported("has more than " + strconv.Itoa(maxArrays) + " alternatives for the items of its array")
		}
		for _, item := range slices.Concat(p.arrays...) {
			object = object || item.named&(arrayKind|objectKind) != 0
		}
	}
	if object {
		return unsupported("has an object or nested array value")
	}
	return p
}

// maxArrays is the most ways to read an array: each can cost a validation of the whole array.
const maxArrays = 16

// positionOf returns the position of schemas made by judgeOf. A schema names the types of "type" and
// implies those of the values of "enum" and "const", and number by a numeric keyword, itself or through
// $ref, allOf, anyOf and oneOf. null is neither, since the text of a parameter is never null.
func positionOf(judges []*jsonschema.Schema) position {
	kindOfName := map[string]kinds{
		"integer": integerKind, "number": numberKind, "boolean": booleanKind,
		"string": stringKind, "array": arrayKind, "object": objectKind,
	}
	p := position{judges: judges}
	walked := map[*jsonschema.Schema]bool{}
	var walk func(*jsonschema.Schema)
	walk = func(s *jsonschema.Schema) {
		if s == nil || walked[s] {
			return
		}
		walked[s] = true
		if s.Types != nil {
			for _, name := range s.Types.ToStrings() {
				p.named |= kindOfName[name]
			}
		}
		for _, value := range literals(s) {
			p.implied |= kindOf(value)
		}
		if s.Minimum != nil || s.Maximum != nil || s.ExclusiveMinimum != nil || s.ExclusiveMaximum != nil || s.MultipleOf != nil {
			p.implied |= numberKind
		}
		walk(s.Ref)
		for _, branch := range slices.Concat(s.AllOf, s.AnyOf, s.OneOf) {
			walk(branch)
		}
	}
	for _, judge := range judges {
		walk(judge.If)
	}
	return p
}

// literals returns the values of the enum and const of a prepared schema.
func literals(s *jsonschema.Schema) []any {
	var values []any
	for _, extension := range s.Extensions {
		if rule, ok := extension.(allowedRule); ok {
			values = append(values, rule.values...)
		}
	}
	return values
}

// kindOf returns the type of a number, boolean or string, and nothing for another value.
func kindOf(value any) kinds {
	switch value := value.(type) {
	case json.Number:
		if _, _, whole := parseInteger(value.String()); whole {
			return integerKind
		}
		return numberKind
	case bool:
		return booleanKind
	case string:
		return stringKind
	}
	return 0
}

// waysOf returns, for each choice of one branch of every anyOf and oneOf that s applies to an array, the
// schemas that then have a rule for its items, in the order of the document. Choices with the same
// schemas are one, and one that allows no array is none. within holds the schemas that led to s: the
// library refuses a value for which a schema leads back to itself.
//
// Past maxArrays the ways are too many, and the rest of them are left out.
func waysOf(s *jsonschema.Schema, within []*jsonschema.Schema) [][]*jsonschema.Schema {
	values := literals(s)
	isArray := func(value any) bool {
		_, ok := value.([]any)
		return ok
	}
	switch {
	case slices.Contains(within, s),
		s.Bool != nil && !*s.Bool,
		s.Types != nil && !slices.Contains(s.Types.ToStrings(), "array"),
		len(values) > 0 && !slices.ContainsFunc(values, isArray):
		return nil
	}
	within = append(slices.Clip(within), s)

	ways := [][]*jsonschema.Schema{nil}
	if len(s.PrefixItems) > 0 || itemsOf(s) != nil {
		ways[0] = []*jsonschema.Schema{s}
	}
	and := func(others [][]*jsonschema.Schema) {
		var both [][]*jsonschema.Schema
		for _, way := range ways {
			for _, other := range others {
				joined := slices.Concat(way, other)
				same := func(w []*jsonschema.Schema) bool { return slices.Equal(w, joined) }
				if len(both) <= maxArrays && !slices.ContainsFunc(both, same) {
					both = append(both, joined)
				}
			}
		}
		ways = both
	}
	if s.Ref != nil {
		and(waysOf(s.Ref, within))
	}
	for _, schema := range s.AllOf {
		and(waysOf(schema, within))
	}
	for _, branches := range [][]*jsonschema.Schema{s.AnyOf, s.OneOf} {
		if len(branches) == 0 {
			continue
		}
		var either [][]*jsonschema.Schema
		for _, branch := range branches {
			either = append(either, waysOf(branch, within)...)
		}
		and(either)
	}
	return ways
}

// itemsOf returns the schema of the items past prefixItems, nil when there is none.
func itemsOf(s *jsonschema.Schema) *jsonschema.Schema {
	if items, ok := s.Items.(*jsonschema.Schema); ok { // before draft 2020-12
		return items
	}
	return s.Items2020
}

// positionsOf returns the positions of the items that the schemas of way rule. The last is for every
// later item.
func positionsOf(way []*jsonschema.Schema) []position {
	last := 0
	for _, s := range way {
		last = max(last, len(s.PrefixItems))
	}
	var positions []position
	for at := range last + 1 {
		var judges []*jsonschema.Schema
		for _, s := range way {
			if at < len(s.PrefixItems) {
				judges = append(judges, s.PrefixItems[at])
			} else if items := itemsOf(s); items != nil {
				judges = append(judges, items)
			}
		}
		positions = append(positions, positionOf(judges))
	}
	return positions
}

// read returns the value that items are read as and the schema accepts, or else messages that say what is
// wrong with the first one tried. It tries one value for each of p.arrays and then p.single, never the
// combinations of the readings of items, whose number is exponential. An item is read by the prefixItems
// and items of its position alone, so an array is refused when it is valid only
//   - with an item that does not take the first reading its position accepts, as uniqueItems, contains,
//     oneOf, not and an enum or const of arrays can demand;
//   - with an item of a type that only contains, an enum or const of arrays, if, then, else, not or
//     unevaluatedItems gives.
//
// A list-form items, of draft 7, gives no types either: a document that holds one is not loaded. A string
// with a comma is not tried for a parameter that can be an array.
func (p *parameter) read(items []string) (any, []string) {
	var first any
	var firstErr error
	accepted := func(value any, err error) bool {
		if err == nil && p.judge.Validate(value) == nil {
			return true
		}
		if first == nil && firstErr == nil {
			first, firstErr = value, err
		}
		return false
	}
	for _, positions := range p.arrays {
		if value, err := readItems(positions, items); accepted(value, err) {
			return value, nil
		}
	}
	if len(items) == 1 {
		if value, err := p.single.read(items[0]); accepted(value, err) {
			return value, nil
		}
	}
	if firstErr != nil {
		return nil, []string{firstErr.Error()}
	}
	messages := map[string]bool{}
	check(p.schema, first, func(_ []string, failures iter.Seq[failure]) {
		for f := range failures {
			messages[f.text()] = true
		}
	})
	return nil, slices.Sorted(maps.Keys(messages))
}

func readItems(positions []position, items []string) (any, error) {
	values := make([]any, len(items))
	for i, item := range items {
		value, err := positions[min(i, len(positions)-1)].read(item)
		if err != nil {
			return nil, err
		}
		values[i] = value
	}
	return values, nil
}

// read returns the first reading of text that p accepts, or else its first one, for the schema of the whole
// value to refuse.
func (p position) read(text string) (any, error) {
	values, err := p.readings(text)
	if err != nil {
		return nil, err
	}
	if len(values) == 1 {
		return values[0], nil // there is nothing to choose
	}
	for _, value := range values {
		refuses := func(judge *jsonschema.Schema) bool { return judge.Validate(value) != nil }
		if !slices.ContainsFunc(p.judges, refuses) {
			return value, nil
		}
	}
	return values[0], nil
}

// readings returns what text can be read as, in order of preference: as a number or boolean of a type p
// names, as a string if p names one, as a number or boolean of a type p implies, and as a string if p
// implies one or names any type, since a branch without a type can then allow it. Where p names none, a
// bound such as minimum would let every number it refuses pass as a string. A text with no reading of
// these is a string. The error is for an integer outside int64 where p neither names nor implies a
// string: as a float64 it would pass for the integer the schema names. For the same reason, where p names
// or implies an integer, an implied number is no reading when it rounds the text to one.
func (p position) readings(text string) ([]any, error) {
	var values []any
	literal, err := p.named.literal(text)
	if literal != nil {
		values = append(values, literal)
	}
	if p.named&stringKind != 0 {
		values = append(values, text)
	}
	if literal == nil && err == nil {
		literal, err = p.implied.literal(text)
		if literal != nil && ((p.named|p.implied)&integerKind == 0 || !rounds(literal, text)) {
			values = append(values, literal)
		}
	}
	if p.named&stringKind == 0 && (p.implied&stringKind != 0 || p.named != 0 && err == nil) {
		values = append(values, text)
	}
	if len(values) > 0 {
		return values, nil
	}
	return []any{text}, err
}

// rounds reports whether literal, read from text, is a float64 without a fraction although text has one,
// or is too long to tell.
func rounds(literal any, text string) bool {
	float, ok := literal.(float64)
	if !ok || float != math.Trunc(float) {
		return false
	}
	_, huge := hugeNumber(json.Number(text))
	_, _, whole := parseInteger(text)
	return huge || !whole
}

// literal returns text as the first of integer, number and boolean that k holds and that it is written
// as, and nil when it is none. Numbers follow the grammar of JSON. An integer outside int64 fails unless
// k also holds number.
func (k kinds) literal(text string) (any, error) {
	if k&booleanKind != 0 && (text == "true" || text == "false") {
		return text == "true", nil
	}
	if k&(integerKind|numberKind) == 0 || !isNumber(text) {
		return nil, nil
	}
	if k&integerKind != 0 {
		value, fits, whole := parseInteger(text)
		switch {
		case fits:
			return value, nil
		case whole && k&numberKind == 0:
			return nil, errors.New("is out of range")
		}
	}
	if k&numberKind != 0 {
		if value, err := strconv.ParseFloat(text, 64); err == nil {
			return value, nil
		}
	}
	return nil, nil
}

// isNumber reports whether text is a JSON number, with nothing around it.
func isNumber(text string) bool {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	return text != "" && (text[0] == '-' || digit(text[0])) && digit(text[len(text)-1]) && json.Valid([]byte(text))
}

// parseInteger reads a JSON number, exactly. whole reports that it has no fraction, and fits that it is
// also within int64: value means nothing otherwise. A number that hugeNumber finds counts as whole and
// outside int64, whatever its value: the arithmetic that reads it is not bounded.
func parseInteger(text string) (value int64, fits, whole bool) {
	if _, huge := hugeNumber(json.Number(text)); huge {
		return value, false, true
	}
	number, _ := new(big.Rat).SetString(text) // never fails on a JSON number
	integer := number.Num()
	return integer.Int64(), number.IsInt() && integer.IsInt64(), number.IsInt()
}
