package resilience

import (
	"context"
	"strings"
)

// composed is the Policy Compose returns for two or more members.
type composed struct {
	name    string
	members []Policy
}

// Compose returns one Policy that runs a call through members, the first outermost: the first
// member's Do calls the second's, and the last member's Do calls the operation. It returns a
// *ConfigError for the policy "compose" when members is empty or one of them is nil, and the
// member itself when there is one. The result is named after its members, their names joined with
// ">". The same policy may appear more than once, and a composed policy may be a member.
//
// The composed policy emits no events of its own and refuses nothing: every error is the error of
// the member that produced it.
func Compose(members ...Policy) (Policy, error) {
	if len(members) == 0 {
		return nil, NewConfigError("compose", "members", "no members")
	}
	names := make([]string, len(members))
	for i, m := range members {
		if m == nil {
			return nil, NewConfigError("compose", "members", "member is nil")
		}
		names[i] = m.Name()
	}
	if len(members) == 1 {
		return members[0], nil
	}
	return &composed{name: strings.Join(names, ">"), members: append([]Policy(nil), members...)}, nil
}

// Name returns the names of the members joined with ">".
func (c *composed) Name() string { return c.name }

// Do runs op through the members, the first outermost.
func (c *composed) Do(ctx context.Context, op func(context.Context) error) error {
	return c.run(0, ctx, op)
}

// run calls member i with an operation that continues with member i+1.
func (c *composed) run(i int, ctx context.Context, op func(context.Context) error) error {
	if i == len(c.members) {
		return op(ctx)
	}
	return c.members[i].Do(ctx, func(ctx context.Context) error {
		return c.run(i+1, ctx, op)
	})
}
