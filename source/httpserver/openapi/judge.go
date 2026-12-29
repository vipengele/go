package openapi

import (
	"crypto/sha256"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// judge gives the verdict of schemas on a body and the values within it, and remembers each for as long as
// that body is checked. A recursive schema can lead to one member through several branches, at every level
// of a body: judged anew each time, the work doubles with each level.
//
// It stops at the first thing wrong. A value that breaks a keyword without subschemas is refused before the
// subschemas beside that keyword judge it or anything in it, so none of their patterns costs time on a string
// over its maxLength.
//
// The compiled schemas are shared by concurrent requests, so what is remembered is reached through copies of
// them that belong to the judge. One judge therefore checks one body at a time.
type judge struct {
	copies   map[*jsonschema.Schema]*jsonschema.Schema // by compiled schema, as are rules; both outlive a body
	rules    map[*jsonschema.Schema]*verdictRule
	refused  *jsonschema.ValidationError // an error without causes, which has no failure to visit
	verdicts memory
	digests  map[uintptr]digest // of the objects and arrays compared with others, by identity; nil keeps none
	part     part               // the last one that a partsRule refused
	value    unevaluated        // of the value being judged
}

// judges is the pool of the judges of one server. It is an extension, which refuses nothing, of each
// schema that check is given, so that check finds it.
type judges struct{ pool sync.Pool }

// Validate implements jsonschema.SchemaExt.
func (*judges) Validate(*jsonschema.ValidatorContext, any) {}

// judgesOf returns the pool of a schema that builder.schema returned.
func judgesOf(schema *jsonschema.Schema) *judges {
	for _, extension := range schema.Extensions {
		if p, ok := extension.(*judges); ok {
			return p
		}
	}
	panic("openapi: a schema has no judges")
}

func (p *judges) get() *judge {
	j, ok := p.pool.Get().(*judge)
	if !ok {
		j = &judge{
			copies:  map[*jsonschema.Schema]*jsonschema.Schema{},
			rules:   map[*jsonschema.Schema]*verdictRule{},
			refused: &jsonschema.ValidationError{ErrorKind: &kind.Group{}},
		}
	}
	j.verdicts, j.digests = memory{}, map[uintptr]digest{}
	return j
}

// put takes back a judge that has finished with its body. One that panicked must not be given back, since
// a copy of a schema can be half made.
func (p *judges) put(j *judge) {
	j.verdicts, j.digests = nil, nil // identities mean nothing once the body can be collected
	p.pool.Put(j)
}

// identity returns what tells an object or array of a decoded body from every other value of it. An empty
// array has none, as a scalar has none: all of them share one address.
func identity(value any) (id uintptr, holds bool) {
	switch value := value.(type) {
	case map[string]any:
		id, holds = reflect.ValueOf(value).Pointer(), true
	case []any:
		id, holds = reflect.ValueOf(value).Pointer(), len(value) > 0
	}
	return id, holds
}

// memory holds verdicts on objects and arrays by their identity, which is an address: all of them must exist
// before the first is judged, or one can take the address of another that was collected. Two of them are at
// least 16 bytes apart, so one bit for every 16 bytes tells them apart, and a union of many schemas takes a
// few bits for each value rather than an entry of the map.
type memory map[region]verdicts

// region is the 1024 bytes at an address, as seen by one schema.
type region struct {
	schema *jsonschema.Schema
	number uintptr
}

type verdicts struct{ judged, accepted uint64 }

func placeOf(schema *jsonschema.Schema, id uintptr) (region, uint64) {
	return region{schema, id / 1024}, 1 << (id / 16 % 64)
}

// recall returns the verdict of schema on the value of the identity, if there is one.
func (m memory) recall(schema *jsonschema.Schema, id uintptr) (accepted, judged bool) {
	at, bit := placeOf(schema, id)
	known := m[at]
	return known.accepted&bit != 0, known.judged&bit != 0
}

func (m memory) remember(schema *jsonschema.Schema, id uintptr, accepted bool) {
	at, bit := placeOf(schema, id)
	known := m[at]
	known.judged |= bit
	if accepted {
		known.accepted |= bit
	}
	m[at] = known
}

// verdictRule judges a value by a schema in a validation of its own, once for each object or array. The
// verdict does not depend on what is around the value: the library looks for a cycle of schemas, and for
// what is unevaluated, within one value. Nor does the location that the library copies grow with the depth
// of the value.
type verdictRule struct {
	judge  *judge
	schema *jsonschema.Schema // as compiled
	alone  *jsonschema.Schema // judgeOf the copy of schema, made when first needed
}

// Validate implements jsonschema.SchemaExt.
func (r *verdictRule) Validate(ctx *jsonschema.ValidatorContext, value any) {
	if !r.accepts(value) {
		ctx.AddErr(r.judge.refused)
	}
}

func (r *verdictRule) accepts(value any) bool {
	if r.schema.Bool != nil {
		return *r.schema.Bool
	}
	id, holds := identity(value)
	if holds {
		if accepted, judged := r.judge.verdicts.recall(r.schema, id); judged {
			return accepted
		}
	}
	if r.alone == nil {
		r.alone = judgeOf(r.judge.copyOf(r.schema))
	}
	outer := r.judge.value
	r.judge.value = unevaluated{}
	accepted := r.alone.Validate(value) == nil
	r.judge.value = outer
	if holds {
		r.judge.verdicts.remember(r.schema, id, accepted)
	}
	return accepted
}

// rule returns the rule of a compiled schema.
func (j *judge) rule(schema *jsonschema.Schema) *verdictRule {
	r, ok := j.rules[schema]
	if !ok {
		r = &verdictRule{judge: j, schema: schema}
		j.rules[schema] = r
	}
	return r
}

// member returns the replacement of a schema that prepare put in place of one for a member or element.
func (j *judge) member(shared *jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{Extensions: []jsonschema.SchemaExt{j.rule(shared.If)}}
}

// copyOf returns a schema that accepts the same values as a prepared one and remembers the verdicts on their
// members and elements. It serves a verdict alone, for which the library judges a value by the schemas of an
// allOf in turn, up to the first that refuses it, and only then by what is unevaluated.
func (j *judge) copyOf(schema *jsonschema.Schema) *jsonschema.Schema {
	if c, ok := j.copies[schema]; ok {
		return c
	}
	c := beside(schema, &jsonschema.Schema{Bool: schema.Bool, Types: schema.Types})
	j.copies[schema] = c // before the schemas that can lead back to this one
	if refersAlone(schema) {
		c.Ref = j.copyOf(schema.Ref)
		return c
	}
	c.AllOf = j.assertions(schema)
	if schema.Ref != nil {
		c.AllOf = append(c.AllOf, beside(schema, &jsonschema.Schema{Ref: j.copyOf(schema.Ref)}))
	}
	c.AllOf = append(c.AllOf, replaceEach(schema.AllOf, j.copyOf)...)
	if schema.If != nil || len(schema.DependentSchemas)+len(schema.Dependencies) > 0 {
		conditional := beside(schema, &jsonschema.Schema{
			If: replaceOne(schema.If, j.copyOf), Then: schema.Then, Else: schema.Else,
			DependentSchemas: schema.DependentSchemas, Dependencies: schema.Dependencies,
		})
		replaceInPlace(conditional, j.copyOf)
		c.AllOf = append(c.AllOf, conditional)
	}
	c.AllOf = append(c.AllOf, j.alternatives(schema)...)
	if s := schema; s.Properties != nil || s.PatternProperties != nil || s.AdditionalProperties != nil || namesOf(s) != nil ||
		s.PrefixItems != nil || itemsOf(s) != nil {
		c.AllOf = append(c.AllOf, extended(partsRule{j, schema}))
	}
	if schema.UnevaluatedProperties != nil || schema.UnevaluatedItems != nil {
		c.AllOf = append(c.AllOf, extended(passedRule{j, schema}))
		rule := func(shared *jsonschema.Schema) *jsonschema.Schema {
			return extended(unevaluatedRule{j, schema, j.rule(shared.If)})
		}
		c.UnevaluatedProperties = replaceOne(schema.UnevaluatedProperties, rule)
		c.UnevaluatedItems = replaceOne(schema.UnevaluatedItems, rule)
	}
	return c
}

// beside has keywords, some of those of schema, judged as they are within it.
func beside(schema, keywords *jsonschema.Schema) *jsonschema.Schema {
	keywords.Location, keywords.DraftVersion = schema.Location, schema.DraftVersion
	return keywords
}

func extended(rule jsonschema.SchemaExt) *jsonschema.Schema {
	return &jsonschema.Schema{Extensions: []jsonschema.SchemaExt{rule}}
}

// refersAlone reports whether nothing beside the $ref of schema counts, as before draft 2019-09.
func refersAlone(schema *jsonschema.Schema) bool {
	return schema.Ref != nil && schema.DraftVersion < 2019
}

// assertions returns the keywords of schema without subschemas, but for its type: first the bounds, so that
// nothing whose work grows with the length of a string or an array is judged of one that is too long.
func (j *judge) assertions(schema *jsonschema.Schema) []*jsonschema.Schema {
	bounds := &jsonschema.Schema{
		MinLength: schema.MinLength, MaxLength: schema.MaxLength, MinItems: schema.MinItems, MaxItems: schema.MaxItems,
		MinProperties: schema.MinProperties, MaxProperties: schema.MaxProperties,
		Required: schema.Required, DependentRequired: schema.DependentRequired,
	}
	others := &jsonschema.Schema{
		Format: schema.Format, Pattern: schema.Pattern, MultipleOf: schema.MultipleOf, Minimum: schema.Minimum,
		Maximum: schema.Maximum, ExclusiveMinimum: schema.ExclusiveMinimum, ExclusiveMaximum: schema.ExclusiveMaximum,
	}
	for _, extension := range schema.Extensions {
		if rule, ok := extension.(allowedRule); ok {
			rule.judge = j
			others.Extensions = append(others.Extensions, rule)
		}
	}
	if schema.UniqueItems {
		others.Extensions = append(others.Extensions, uniqueRule{j})
	}
	var stated []*jsonschema.Schema
	for _, keywords := range []*jsonschema.Schema{bounds, others} {
		if !reflect.ValueOf(*keywords).IsZero() {
			stated = append(stated, beside(schema, keywords))
		}
	}
	return stated
}

// alternatives returns the keywords of schema whose subschemas can refuse a value, a member or an element that
// the keyword accepts, so that a failure is always one of the value itself. An anyOf and a oneOf are judged as
// one, since their error would hold those of every branch.
func (j *judge) alternatives(schema *jsonschema.Schema) []*jsonschema.Schema {
	var stated []*jsonschema.Schema
	add := func(keywords *jsonschema.Schema) { stated = append(stated, beside(schema, keywords)) }
	if schema.AnyOf != nil {
		one := beside(schema, &jsonschema.Schema{AnyOf: replaceEach(schema.AnyOf, j.copyOf)})
		add(&jsonschema.Schema{AnyOf: []*jsonschema.Schema{judgeOf(one)}})
	}
	if schema.OneOf != nil {
		one := beside(schema, &jsonschema.Schema{OneOf: replaceEach(schema.OneOf, j.copyOf)})
		add(&jsonschema.Schema{OneOf: []*jsonschema.Schema{judgeOf(one)}})
	}
	if schema.Not != nil {
		add(&jsonschema.Schema{Not: j.copyOf(schema.Not)})
	}
	if schema.Contains != nil {
		add(&jsonschema.Schema{Contains: j.member(schema.Contains), MinContains: schema.MinContains, MaxContains: schema.MaxContains})
	}
	if _, isList := schema.Items.([]*jsonschema.Schema); isList { // of draft 7, which no loaded document holds
		listed := &jsonschema.Schema{Items: schema.Items, AdditionalItems: schema.AdditionalItems}
		replaceMembers(listed, j.member)
		add(listed)
	}
	return stated
}

// part is a member of an object, the name of one or an element of an array, with a schema that judges it.
type part struct {
	name   string // of the member
	index  int    // of the element
	isName bool
	value  any
	schema *jsonschema.Schema // as compiled, and nil for a member that additionalProperties forbids
}

// namesOf returns the propertyNames of a prepared schema.
func namesOf(s *jsonschema.Schema) *jsonschema.Schema {
	for _, extension := range s.Extensions {
		if rule, ok := extension.(nameRule); ok {
			return rule.names
		}
	}
	return nil
}

// partsOf yields the parts of value that s judges: members by their names, so that the first one refused is the
// same every time, and elements in order. A name comes ahead of the schemas of its member, since finding those
// matches it by the patterns of patternProperties.
func partsOf(s *jsonschema.Schema, value any) iter.Seq[part] {
	return func(yield func(part) bool) {
		switch value := value.(type) {
		case map[string]any:
			names := namesOf(s)
			for _, name := range slices.Sorted(maps.Keys(value)) {
				if names != nil && !yield(part{name: name, isName: true, value: name, schema: names}) {
					return
				}
				judges := byName(s, name)
				slices.SortFunc(judges, func(a, b *jsonschema.Schema) int { return strings.Compare(a.Location, b.Location) })
				for _, judge := range judges {
					if !yield(part{name: name, value: value[name], schema: judge.If}) {
						return
					}
				}
				if len(judges) == 0 && s.AdditionalProperties == false && !yield(part{name: name}) {
					return
				}
			}
		case []any:
			items := itemsOf(s)
			for i, element := range value {
				judge := items
				if i < len(s.PrefixItems) {
					judge = s.PrefixItems[i]
				}
				if judge == nil || !yield(part{index: i, value: element, schema: judge.If}) {
					return
				}
			}
		}
	}
}

// partsRule judges the members and elements of a value up to the first one refused. The library judges every
// element, and matches a name by the patterns of patternProperties before a nameRule judges it.
type partsRule struct {
	judge  *judge
	schema *jsonschema.Schema // as compiled
}

// Validate implements jsonschema.SchemaExt.
func (r partsRule) Validate(ctx *jsonschema.ValidatorContext, value any) {
	object, isObject := value.(map[string]any)
	for p := range partsOf(r.schema, value) {
		if p.schema == nil || !r.judge.rule(p.schema).accepts(p.value) {
			r.judge.part = p
			ctx.AddErr(r.judge.refused)
			return
		}
		switch {
		case !isObject:
			ctx.EvaluatedItem(p.index)
		case !p.isName:
			ctx.EvaluatedProp(p.name)
		}
	}
	if r.schema.AdditionalProperties != nil {
		for name := range object {
			ctx.EvaluatedProp(name)
		}
	}
}

// unevaluated is what is known of the members or elements of one value that are left to an unevaluatedProperties
// or unevaluatedItems. The library judges all of them, whatever else refuses the value.
type unevaluated struct {
	passed  map[*jsonschema.Schema]bool // whether all else of a schema accepts the value, and it refused no part so far
	listing *jsonschema.Schema          // when not nil, the parts left to it are listed and not judged
	listed  []string                    // their names or indices, in no order
}

// passedRule is judged by last of the keywords of a schema but for what is unevaluated.
type passedRule struct {
	judge  *judge
	schema *jsonschema.Schema // as compiled
}

// Validate implements jsonschema.SchemaExt.
func (r passedRule) Validate(*jsonschema.ValidatorContext, any) {
	if r.judge.value.passed == nil {
		r.judge.value.passed = map[*jsonschema.Schema]bool{}
	}
	r.judge.value.passed[r.schema] = true
}

// unevaluatedRule judges a part that a schema leaves unevaluated, unless the schema has refused its value before.
type unevaluatedRule struct {
	judge  *judge
	schema *jsonschema.Schema // the one that states the keyword, as compiled
	rule   *verdictRule
}

// Validate implements jsonschema.SchemaExt.
func (r unevaluatedRule) Validate(ctx *jsonschema.ValidatorContext, value any) {
	if r.judge.value.listing == r.schema {
		r.judge.value.listed = append(r.judge.value.listed, ctx.ValueLocation()...)
		return
	}
	if !r.judge.value.passed[r.schema] {
		ctx.AddErr(r.judge.refused)
	} else if !r.rule.accepts(value) {
		r.judge.value.passed[r.schema] = false
		ctx.AddErr(r.judge.refused)
	}
}

// refusal returns the first thing wrong with value, with the location of what it is about, and reports whether
// schema refuses the value. The value must not hold a number that hugeNumber finds.
func (p *judges) refusal(schema *jsonschema.Schema, value any) (location []string, found failure, refused bool) {
	j := p.get()
	if refused = !j.rule(schema).accepts(value); refused {
		location, found = j.first(schema, value, nil, nil)
	}
	p.put(j)
	return location, found, refused
}

// accepts gives the verdict of schema, one of the compiled ones that p is for, on value.
func (p *judges) accepts(schema *jsonschema.Schema, value any) bool {
	j := p.get()
	accepted := j.rule(schema).accepts(value)
	p.put(j)
	return accepted
}

// first returns the location and the failure of the first thing wrong with a value at path that schema refuses.
// It judges again what was judged on the way there, which is remembered of each object and array. around holds
// the schemas that led to this one on the same value.
func (j *judge) first(schema *jsonschema.Schema, value any, path []string, around []*jsonschema.Schema) ([]string, failure) {
	// The verdict on a schema that leads back to itself on the same value depends on where the value entered it.
	unknown := failure{schema: schema.Location, keyword: "schema", message: "does not match its schema"}
	if slices.Contains(around, schema) {
		return path, unknown
	}
	refuses := func(s *jsonschema.Schema) bool { return !j.rule(s).accepts(value) }
	broken := func(stated ...*jsonschema.Schema) (found failure, refused bool) {
		found = unknown // of an error that holds no failure
		for _, keywords := range stated {
			if err := keywords.Validate(value); err != nil {
				eachFailure(err.(*jsonschema.ValidationError), func(f failure) bool { found = f; return false })
				return found, true
			}
		}
		return found, false
	}

	if !refersAlone(schema) {
		own := beside(schema, &jsonschema.Schema{Bool: schema.Bool, Types: schema.Types})
		if f, refused := broken(append([]*jsonschema.Schema{own}, j.assertions(schema)...)...); refused {
			return path, f
		}
	}
	applied := j.applied(schema, value)
	if i := slices.IndexFunc(applied, refuses); i >= 0 {
		return j.first(applied[i], value, path, append(around, schema))
	}
	if refersAlone(schema) {
		return path, unknown
	}
	if f, refused := broken(j.alternatives(schema)...); refused {
		return path, f
	}

	array, isArray := value.([]any)
	if _, refused := broken(extended(partsRule{j, schema})); refused {
		p := j.part
		if p.isName {
			return path, failure{schema: p.schema.Location, keyword: "propertyNames", message: "has an invalid property name"}
		}
		at := append(path, p.name)
		if isArray {
			at = append(path, strconv.Itoa(p.index))
		}
		if p.schema == nil {
			return at, failure{schema: schema.Location, keyword: "additionalProperties", message: "is not allowed"}
		}
		return j.first(p.schema, p.value, at, nil)
	}

	outer := j.value
	j.value = unevaluated{listing: schema}
	_ = judgeOf(j.copyOf(schema)).Validate(value)
	listed := j.value.listed
	j.value = outer
	rest, order := schema.UnevaluatedProperties, strings.Compare
	object, _ := value.(map[string]any)
	held := func(name string) any { return object[name] }
	if isArray {
		index := func(token string) int { i, _ := strconv.Atoi(token); return i }
		rest, order = schema.UnevaluatedItems, func(a, b string) int { return index(a) - index(b) }
		held = func(token string) any { return array[index(token)] }
	}
	slices.SortFunc(listed, order)
	for _, token := range listed {
		if !j.rule(rest.If).accepts(held(token)) {
			return j.first(rest.If, held(token), append(path, token), nil)
		}
	}
	return path, unknown
}

// applied returns the schemas that schema applies to value itself and that all have to accept it.
func (j *judge) applied(schema *jsonschema.Schema, value any) []*jsonschema.Schema {
	if refersAlone(schema) {
		return []*jsonschema.Schema{schema.Ref}
	}
	applied := append([]*jsonschema.Schema{schema.Ref}, schema.AllOf...)
	if schema.If != nil {
		if j.rule(schema.If).accepts(value) {
			applied = append(applied, schema.Then)
		} else {
			applied = append(applied, schema.Else)
		}
	}
	object, _ := value.(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(schema.DependentSchemas)) {
		if _, present := object[name]; present {
			applied = append(applied, schema.DependentSchemas[name])
		}
	}
	return slices.DeleteFunc(applied, func(s *jsonschema.Schema) bool { return s == nil })
}

// replaceVerdicts replaces the keywords of a copy of a prepared schema that have no failure of a member, an
// element or a subschema to list.
func (j *judge) replaceVerdicts(c *jsonschema.Schema) {
	c.Not = replaceOne(c.Not, j.copyOf)
	c.If = replaceOne(c.If, j.copyOf)
	c.Contains = replaceOne(c.Contains, j.member)
	c.Extensions = slices.Clone(c.Extensions)
	for i, extension := range c.Extensions {
		if rule, ok := extension.(allowedRule); ok {
			rule.judge = j
			c.Extensions[i] = rule
		}
	}
	if c.UniqueItems {
		c.UniqueItems = false
		c.Extensions = append(c.Extensions, uniqueRule{j})
	}
}

// uniqueRule judges uniqueItems in place of the library, whose hash is the same for many distinct arrays,
// such as those of 1 and -1, and which compares each pair of elements with one hash.
type uniqueRule struct{ judge *judge }

// Validate implements jsonschema.SchemaExt.
func (u uniqueRule) Validate(ctx *jsonschema.ValidatorContext, value any) {
	array, _ := value.([]any)
	if len(array) < 2 {
		return
	}
	seen := make(map[digest]struct{})
	for _, element := range array {
		d := u.judge.digest(element)
		if _, found := seen[d]; found {
			ctx.AddError(&kind.UniqueItems{})
			return
		}
		seen[d] = struct{}{}
	}
}

// allowedRule judges const or enum in place of the library, which parses both numbers anew for each value it
// compares: a body of numbers takes a CPU second for a few million comparisons. The work here does not
// depend on how many values are allowed.
type allowedRule struct {
	judge   *judge
	values  []any
	texts   map[string]struct{} // the strings of values, since a digest reads all of a long one each time
	digests map[digest]struct{} // of the others
	failure jsonschema.ErrorKind
}

// allowOnly returns a rule that remembers nothing. Those of the copies a judge makes share its digests.
func allowOnly(values []any, failure jsonschema.ErrorKind) allowedRule {
	rule := allowedRule{judge: &judge{}, values: values, texts: map[string]struct{}{}, digests: map[digest]struct{}{}, failure: failure}
	for _, value := range values {
		if text, ok := value.(string); ok {
			rule.texts[text] = struct{}{}
			continue
		}
		rule.digests[rule.judge.digest(value)] = struct{}{}
	}
	return rule
}

// Validate implements jsonschema.SchemaExt.
func (a allowedRule) Validate(ctx *jsonschema.ValidatorContext, value any) {
	var found bool
	if text, ok := value.(string); ok {
		_, found = a.texts[text]
	} else {
		_, found = a.digests[a.judge.digest(value)]
	}
	if !found {
		ctx.AddError(a.failure)
	}
}

type digest = [sha256.Size]byte

// digest returns the same for two values that JSON Schema has equal, and for no others. What is hashed
// begins with the type and is otherwise one text or digests of one length, so it reads in one way only.
func (j *judge) digest(value any) digest {
	text := func(kind, text string) digest { return sha256.Sum256([]byte(kind + text)) }
	id, holds := identity(value)
	if holds {
		if d, found := j.digests[id]; found {
			return d
		}
	}
	hash := sha256.New()
	add := func(value any) {
		d := j.digest(value)
		hash.Write(d[:])
	}
	switch value := value.(type) {
	case nil:
		return text("null", "")
	case bool:
		return text("boolean", strconv.FormatBool(value))
	case string:
		return text("string", value)
	case []any:
		hash.Write([]byte("array"))
		for _, element := range value {
			add(element)
		}
	case map[string]any:
		hash.Write([]byte("object"))
		for _, name := range slices.Sorted(maps.Keys(value)) {
			add(name)
			add(value[name])
		}
	default:
		return text("number", plainNumber(fmt.Sprint(value)))
	}
	d := digest(hash.Sum(nil))
	if holds && j.digests != nil {
		j.digests[id] = d
	}
	return d
}

// plainNumber returns the one text of every way to write a JSON number: its digits, without zeros around
// them, and a power of ten, which is not expanded. The exponent of a number judged has at most three
// digits, since check refuses others before.
func plainNumber(text string) string {
	unsigned, negative := strings.CutPrefix(text, "-")
	mantissa, exponent, _ := strings.Cut(strings.ToLower(unsigned), "e")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0"
	}
	power, _ := strconv.Atoi(exponent) // 0 when there is none
	significant := strings.TrimRight(digits, "0")
	power += len(digits) - len(significant) - len(fraction)
	if negative {
		significant = "-" + significant
	}
	return significant + "e" + strconv.Itoa(power)
}
