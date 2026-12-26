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
				if schema != nil {
					schemas = append(schemas, schema)
				}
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
		l.members(c, nil, object, schemas)
	}
}

func (l *caseLoader) bodyProblem(c *mockCase, location []string, message string) {
	place := "request.body"
	if len(location) > 0 {
		place += " " + pointerOf(location)
	}
	l.report(ProblemInvalidCaseBody, c, c.body.line, "%s %s", place, message)
}

// members checks the members a case names of the object at location, to which schemas apply. An object
// among them is partial, as the body is: only its own members are judged, since what its schema requires
// can be left out. Every other value is judged whole.
func (l *caseLoader) members(c *mockCase, location []string, object map[string]any, schemas []*jsonschema.Schema) {
	if len(object) == 0 {
		l.bodyProblem(c, location, "names no member")
		return
	}
	schemas = appliedInPlace(schemas)
	for _, name := range slices.Sorted(maps.Keys(object)) {
		at := append(slices.Clip(location), name)
		value := object[name]
		judges := memberJudges(schemas, name)
		nested, isObject := value.(map[string]any)
		accepts := func(judge *jsonschema.Schema) bool { return judge.Validate(value) == nil }
		switch {
		case len(judges) == 0:
			l.bodyProblem(c, at, "is not named by the schema")
		case isObject:
			inner := make([]*jsonschema.Schema, len(judges))
			for i, judge := range judges {
				inner[i] = judge.If
			}
			l.members(c, at, nested, inner)
		case !slices.ContainsFunc(judges, accepts):
			message := "is refused by every schema that names it"
			// The errors of the elements of a list say only that one is refused, which reads as the list being so.
			if _, isList := value.([]any); !isList {
				message += ": " + strings.Join(brokenRules(judges, value), "; ")
			}
			l.bodyProblem(c, at, message)
		}
	}
}

// appliedInPlace returns schemas and every schema they apply to the same value, each once, since a schema
// can lead back to itself.
func appliedInPlace(schemas []*jsonschema.Schema) []*jsonschema.Schema {
	var found []*jsonschema.Schema
	seen := map[*jsonschema.Schema]bool{}
	var walk func(*jsonschema.Schema)
	walk = func(s *jsonschema.Schema) {
		if s == nil || seen[s] {
			return
		}
		seen[s] = true
		found = append(found, s)
		for _, next := range slices.Concat([]*jsonschema.Schema{s.Ref, s.If, s.Then, s.Else}, s.AllOf, s.AnyOf, s.OneOf) {
			walk(next)
		}
		for _, next := range s.DependentSchemas {
			walk(next)
		}
	}
	for _, s := range schemas {
		walk(s)
	}
	return found
}

// memberJudges returns the schemas that name the member, each as prepare leaves it: made by judgeOf.
func memberJudges(schemas []*jsonschema.Schema, name string) []*jsonschema.Schema {
	var judges []*jsonschema.Schema
	for _, s := range schemas {
		property, matched := s.Properties[name]
		if matched {
			judges = append(judges, property)
		}
		for pattern, judge := range s.PatternProperties {
			if pattern.MatchString(name) {
				judges = append(judges, judge)
				matched = true
			}
		}
		if matched {
			continue
		}
		// A boolean additionalProperties names nothing, and leaves nothing unevaluated.
		switch additional := s.AdditionalProperties.(type) {
		case *jsonschema.Schema:
			judges = append(judges, additional)
		case nil:
			if rest := s.UnevaluatedProperties; rest != nil && rest.If.Bool == nil && !evaluatedInPlace(s, name) {
				judges = append(judges, rest)
			}
		}
	}
	return judges
}

// evaluatedInPlace reports whether the schemas that s applies to the same value evaluate the member in every
// request that has it, which leaves it out of the unevaluatedProperties of s. What a schema that refuses the
// value evaluates does not count: of anyOf and oneOf every branch must evaluate the member, and of a
// conditional both else and one of if and then. A schema that leads back to itself evaluates nothing by that.
func evaluatedInPlace(s *jsonschema.Schema, name string) bool {
	path := map[*jsonschema.Schema]bool{} // only those being walked: branches can share a schema
	var applied func(*jsonschema.Schema) bool
	evaluates := func(next *jsonschema.Schema) bool {
		if next == nil || path[next] {
			return false
		}
		if _, named := next.Properties[name]; named || next.AdditionalProperties != nil || next.UnevaluatedProperties != nil {
			return true
		}
		for pattern := range next.PatternProperties {
			if pattern.MatchString(name) {
				return true
			}
		}
		return applied(next)
	}
	every := func(branches []*jsonschema.Schema) bool {
		return len(branches) > 0 && !slices.ContainsFunc(branches, func(b *jsonschema.Schema) bool { return !evaluates(b) })
	}
	applied = func(s *jsonschema.Schema) bool {
		path[s] = true
		defer delete(path, s)
		return evaluates(s.Ref) || slices.ContainsFunc(s.AllOf, evaluates) || every(s.AnyOf) || every(s.OneOf) ||
			evaluates(s.DependentSchemas[name]) || evaluates(s.Else) && (evaluates(s.If) || evaluates(s.Then))
	}
	return applied(s)
}

// brokenRules returns the rules of the schemas of judges that value, which is no list or object, breaks.
func brokenRules(judges []*jsonschema.Schema, value any) []string {
	rules := map[string]bool{}
	for _, judge := range judges {
		var refused *jsonschema.ValidationError
		if errors.As(judge.If.Validate(value), &refused) {
			eachFailure(refused, func(f failure) bool {
				rules[f.text()] = true
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(rules))
}
