package redaction

import "strconv"

// Rule is a [Finder] paired with a [Strategy]: what the Finder locates, the Strategy replaces. In
// a [Redaction] the first Rule that claims a node wins, as [Redaction] describes. The zero Rule
// finds nothing.
type Rule struct {
	finder   Finder
	strategy Strategy
	// id names a Rule of a Policy, so adding the Policy to a Redaction that holds it adds nothing.
	// A Rule built by [NewRule] has none.
	id string
}

// NewRule returns the Rule that replaces what f finds as s says.
func NewRule(f Finder, s Strategy) Rule { return Rule{finder: f, strategy: s} }

// policy returns rules, the Rules of the Policy name in order, each with an id of its own.
func policy(name string, rules ...Rule) []Rule {
	for i := range rules {
		rules[i].id = name + "/" + strconv.Itoa(i)
	}
	return rules
}
