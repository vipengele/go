package openapi

import (
	"crypto/sha256"
	"fmt"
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
// The compiled schemas are shared by concurrent requests, so what is remembered is reached through copies of
// them that belong to the judge. One judge therefore checks one body at a time.
type judge struct {
	copies   map[*jsonschema.Schema]*jsonschema.Schema // by compiled schema, as are rules; both outlive a body
	rules    map[*jsonschema.Schema]*verdictRule
	refused  *jsonschema.ValidationError // an error without causes, which has no failure to visit
	verdicts memory
	digests  map[uintptr]digest // of the objects and arrays compared with others, by identity; nil keeps none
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
	id, holds := identity(value)
	if holds {
		if accepted, judged := r.judge.verdicts.recall(r.schema, id); judged {
			return accepted
		}
	}
	if r.alone == nil {
		r.alone = judgeOf(r.judge.copyOf(r.schema))
	}
	accepted := r.alone.Validate(value) == nil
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

// copyOf returns a copy of a prepared schema that accepts the same values and remembers the verdicts on
// their members and elements.
func (j *judge) copyOf(schema *jsonschema.Schema) *jsonschema.Schema {
	if c, ok := j.copies[schema]; ok {
		return c
	}
	c := new(*schema)
	j.copies[schema] = c // before the schemas that can lead back to this one
	replaceMembers(c, j.member)
	replaceInPlace(c, j.copyOf)
	c.AnyOf = replaceEach(c.AnyOf, j.copyOf)
	c.OneOf = replaceEach(c.OneOf, j.copyOf)
	j.replaceVerdicts(c)
	return c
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
