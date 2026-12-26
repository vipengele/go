package openapi

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// ProblemInvalidCaseBody is a request body of a mock case that no request of its operation can hold: one
// that is not an object of named members, a member its schema does not name, or a value it refuses.
const ProblemInvalidCaseBody ProblemKind = "invalid_case_body"

// body reports what is wrong with the body a case names for the request.
func (l *caseLoader) body(checker *checker, c *mockCase) {
	if !c.body.present {
		return
	}
	takesJSON := false
	var schemas []*jsonschema.Schema // of every media type a JSON body can fall under
	if checker.body != nil {
		for mediaType, schema := range checker.body.content {
			// A range holds the JSON types under it.
			if isJSON(mediaType) || strings.HasSuffix(mediaType, "/*") {
				takesJSON = true
				if schema == nil {
					schema = &jsonschema.Schema{Bool: new(true)} // accepts every value and names none
				}
				schemas = append(schemas, schema)
			}
		}
	}
	object, isObject := c.body.value.(map[string]any)
	switch {
	case !takesJSON:
		l.bodyProblem(c, nil, "is named for an operation that takes no JSON body")
	case !isObject:
		l.bodyProblem(c, nil, "is not an object")
	case deeper(object, maxDepth):
		l.bodyProblem(c, nil, "is nested too deeply")
	default:
		if location, found := hugeNumber(object); found {
			slices.Reverse(location)
			l.bodyProblem(c, location, "is out of range")
			return
		}
		l.members(c, (&judges{}).get(), nil, object, schemas, schemas)
	}
}

func (l *caseLoader) bodyProblem(c *mockCase, location []string, message string) {
	place := "request.body"
	if len(location) > 0 {
		place += " " + pointerOf(location)
	}
	l.report(ProblemInvalidCaseBody, c, c.body.line, "%s %s", place, message)
}

// members checks the members a case names of the object at location of a body that one of schemas judges, where
// applied are the schemas that can apply to the object itself. An object among the members is partial, as the
// body is: only its own members are judged, since what its schema requires can be left out. Every other value is
// judged whole.
//
// Whether a schema names a member and whether a request can hold its value are asked apart. The first is read
// off the schemas alone: one can name a member of a value that another accepts, or that it refuses itself.
func (l *caseLoader) members(c *mockCase, judge *judge, location []string, object map[string]any, schemas, applied []*jsonschema.Schema) {
	if len(object) == 0 {
		l.bodyProblem(c, location, "names no member")
		return
	}
	applied = appliedInPlace(applied)
	for _, name := range slices.Sorted(maps.Keys(object)) {
		at := append(slices.Clip(location), name)
		naming := namingSchemas(applied, name)
		if len(naming) == 0 {
			l.bodyProblem(c, at, "is not named by the schema")
			continue
		}
		if nested, isObject := object[name].(map[string]any); isObject {
			l.members(c, judge, at, nested, schemas, naming)
			continue
		}
		member := namedMember{judge: judge, location: at, value: object[name], rules: map[string]bool{}, known: map[place]outcome{}}
		if slices.ContainsFunc(schemas, func(s *jsonschema.Schema) bool { return member.apply(s, 0).possible() }) {
			continue
		}
		message := "is refused by the schema"
		if len(member.rules) > 0 {
			message += ": " + strings.Join(slices.Sorted(maps.Keys(member.rules)), "; ")
		}
		l.bodyProblem(c, at, message)
	}
}

// appliedInPlace returns schemas and every schema they apply to the same value, each once, since a schema can
// lead back to itself.
func appliedInPlace(schemas []*jsonschema.Schema) []*jsonschema.Schema {
	var found []*jsonschema.Schema
	seen := map[*jsonschema.Schema]bool{nil: true}
	var walk func(...*jsonschema.Schema)
	walk = func(next ...*jsonschema.Schema) {
		for _, s := range next {
			if seen[s] {
				continue
			}
			seen[s] = true
			found = append(found, s)
			walk(s.Ref, s.Not, s.If, s.Then, s.Else)
			walk(slices.Concat(s.AllOf, s.AnyOf, s.OneOf)...)
			walk(slices.Collect(maps.Values(s.DependentSchemas))...)
		}
	}
	walk(schemas...)
	return found
}

// namingSchemas returns the schemas that those of applied give the member called name. A boolean
// additionalProperties or unevaluatedProperties names nothing, nor does an unevaluatedProperties of {}, which is
// compiled as true. Any other unevaluatedProperties names each member that the keywords beside it leave, also one
// that another schema may evaluate: that depends on the request.
func namingSchemas(applied []*jsonschema.Schema, name string) []*jsonschema.Schema {
	var naming []*jsonschema.Schema
	for _, s := range applied {
		judges := byName(s, name)
		if len(judges) == 0 && s.AdditionalProperties == nil && s.UnevaluatedProperties != nil && s.UnevaluatedProperties.If.Bool == nil {
			judges = append(judges, s.UnevaluatedProperties)
		}
		for _, judge := range judges {
			naming = append(naming, judge.If)
		}
	}
	return naming
}

// byName returns the schemas, made by judgeOf, that the properties and patternProperties of s give the member
// called name, or else its additionalProperties when that is not a boolean.
func byName(s *jsonschema.Schema, name string) []*jsonschema.Schema {
	var judges []*jsonschema.Schema
	if property, ok := s.Properties[name]; ok {
		judges = append(judges, property)
	}
	for pattern, judge := range s.PatternProperties {
		if pattern.MatchString(name) {
			judges = append(judges, judge)
		}
	}
	if additional, ok := s.AdditionalProperties.(*jsonschema.Schema); ok && len(judges) == 0 {
		judges = append(judges, additional)
	}
	return judges
}

// namedMember is one member a case names, whose value is no object, judged by what the schemas of the body can
// make of any request that holds it.
type namedMember struct {
	judge    *judge // of this one body, since it knows values by their addresses
	location []string
	value    any
	rules    map[string]bool // those that value breaks
	known    map[place]outcome
}

// place is a schema applied to the object that holds the name at depth of a location.
type place struct {
	schema *jsonschema.Schema
	depth  int
}

// outcome is how a schema can accept an object that holds a member: with the member evaluated, or with it left
// to an unevaluatedProperties around the schema. A schema that can do neither refuses every such object.
//
// An outcome can claim too much, never too little, so what is not possible is refused in every request. No
// outcome says that a schema surely accepts, which is what "not", the else of an "if" and the other branches
// of a "oneOf" would need to refuse more.
type outcome struct{ evaluated, left bool }

func (o outcome) possible() bool { return o.evaluated || o.left }

// and returns the outcome of two schemas that must both accept.
func (o outcome) and(p outcome) outcome {
	return outcome{evaluated: o.evaluated && p.possible() || o.left && p.evaluated, left: o.left && p.left}
}

// or returns the outcome of two schemas of which either can be the one that accepts.
func (o outcome) or(p outcome) outcome {
	return outcome{evaluated: o.evaluated || p.evaluated, left: o.left || p.left}
}

// apply returns the outcome of s on the object that holds the name at depth.
func (m *namedMember) apply(s *jsonschema.Schema, depth int) outcome {
	if s.Bool != nil {
		return outcome{left: *s.Bool}
	}
	at := place{s, depth}
	if known, ok := m.known[at]; ok {
		return known
	}
	m.known[at] = outcome{evaluated: true, left: true} // for a schema that leads back to itself

	result := outcome{left: s.Types == nil || slices.Contains(s.Types.ToStrings(), "object")}
	result = result.and(m.own(s, depth))
	if s.Ref != nil {
		result = result.and(m.apply(s.Ref, depth))
	}
	for _, all := range s.AllOf {
		result = result.and(m.apply(all, depth))
	}
	for _, branches := range [][]*jsonschema.Schema{s.AnyOf, s.OneOf} {
		if len(branches) > 0 {
			var either outcome
			for _, branch := range branches {
				either = either.or(m.apply(branch, depth))
			}
			result = result.and(either)
		}
	}
	if s.If != nil {
		holds, fails := m.apply(s.If, depth), outcome{left: true}
		if s.Then != nil {
			holds = holds.and(m.apply(s.Then, depth))
		}
		if s.Else != nil {
			fails = m.apply(s.Else, depth)
		}
		result = result.and(holds.or(fails))
	}
	for _, name := range slices.Sorted(maps.Keys(s.DependentSchemas)) {
		dependent := m.apply(s.DependentSchemas[name], depth)
		if name != m.location[depth] && !slices.Contains(s.Required, name) {
			dependent = dependent.or(outcome{left: true})
		}
		result = result.and(dependent)
	}
	if rest := s.UnevaluatedProperties; rest != nil {
		result = outcome{evaluated: result.evaluated || result.left && m.accepts(rest, depth)}
	}
	m.known[at] = result
	return result
}

// own returns the outcome of the properties, patternProperties and additionalProperties of s.
func (m *namedMember) own(s *jsonschema.Schema, depth int) outcome {
	judges := byName(s, m.location[depth])
	if len(judges) == 0 {
		allowed, isBool := s.AdditionalProperties.(bool)
		if !isBool {
			return outcome{left: true}
		}
		judges = append(judges, judgeOf(&jsonschema.Schema{Bool: &allowed}))
	}
	accepted := true
	for _, judge := range judges {
		accepted = m.accepts(judge, depth) && accepted // each one, for the rules that value breaks
	}
	return outcome{evaluated: accepted}
}

// accepts reports whether judge, made by judgeOf, can accept the value of the name at depth.
func (m *namedMember) accepts(judge *jsonschema.Schema, depth int) bool {
	if depth+1 < len(m.location) {
		return m.apply(judge.If, depth+1).possible()
	}
	// The errors of the elements of a list say only that one is refused, which reads as the list being so. The
	// judge of the body gives the verdict alone, since a recursive schema can lead to one element along many paths.
	if list, isList := m.value.([]any); isList {
		return m.judge.rule(judge.If).accepts(list)
	}
	var refused *jsonschema.ValidationError
	if !errors.As(judge.If.Validate(m.value), &refused) {
		return true
	}
	eachFailure(refused, func(f failure) bool {
		m.rules[f.text()] = true
		return true
	})
	return false
}
