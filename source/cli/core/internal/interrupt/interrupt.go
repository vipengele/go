// Package interrupt lets a run function hold the interrupts of its run through the run's context.
package interrupt

import "context"

// holdKey is the context key of the function [Hold] calls.
type holdKey struct{}

// With returns a copy of ctx in which [Hold] calls hold.
func With(ctx context.Context, hold func() (release func())) context.Context {
	return context.WithValue(ctx, holdKey{}, hold)
}

// Hold makes the run ctx belongs to ignore its interrupts until release is called: they neither
// cancel the run nor count toward the second one, which abandons it. Every interrupt the run took
// before Hold has had its effect once Hold returns. A run holds its interrupts once at a time. In a
// context without a hold, as of a run with no interrupts to watch, Hold and release do nothing.
func Hold(ctx context.Context) (release func()) {
	hold, ok := ctx.Value(holdKey{}).(func() func())
	if !ok {
		return func() {}
	}
	return hold()
}
