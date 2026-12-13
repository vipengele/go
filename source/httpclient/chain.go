package httpclient

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
)

// A Chain collects the Filters that sit between a caller and an Engine. Build places them by
// Order, the lower outermost, and ends the chain in the Engine.
//
// Each name appears once: a Filter added under the name of one already in the Chain replaces it,
// takes its place in the sequence of additions and keeps its own order. Filters that share an
// order sit in that sequence, the first added outermost.
//
// The zero value is an empty Chain, ready to use. A Chain is not safe for concurrent use; the
// Transport Build returns is as safe as its Filters and Engine are.
type Chain struct {
	filters []Filter
}

// Add adds f to the Chain, replacing a Filter of the same name, and returns the Chain. A nil f,
// or one with an empty name, is kept and refused by Build. A typed nil pointer held in a Filter is
// not nil to Add, which calls its methods: a Filter is never a nil pointer.
func (c *Chain) Add(f Filter) *Chain {
	if f != nil && f.Name() != "" {
		for i, existing := range c.filters {
			if existing != nil && existing.Name() == f.Name() {
				c.filters[i] = f

				return c
			}
		}
	}

	c.filters = append(c.filters, f)

	return c
}

// Build returns the Transport that sends each request through the Chain's Filters and then
// engine, which is any Transport. A Chain with no Filters returns engine itself.
//
// Build returns a *ConfigError when engine is nil (a nil interface, a nil TransportFunc or a nil
// *Engine), when a Filter is nil, has an empty name or
// wraps to a nil Transport, and a *DuplicateOrderError when Filters share an order and not every
// one of them allows it. Of several orders shared that way, the lowest is reported.
func (c *Chain) Build(engine Transport) (Transport, error) {
	if isNilTransport(engine) {
		return nil, &ConfigError{Field: "Engine", Reason: "is nil"}
	}

	for i, f := range c.filters {
		if f == nil {
			return nil, &ConfigError{Field: "Filter", Reason: fmt.Sprintf("filter %d is nil", i)}
		}

		if f.Name() == "" {
			return nil, &ConfigError{Field: "Filter.Name", Reason: fmt.Sprintf("filter %d has an empty name", i)}
		}
	}

	sorted := slices.Clone(c.filters)
	slices.SortStableFunc(sorted, func(a, b Filter) int {
		return cmp.Compare(a.Order(), b.Order())
	})

	if err := checkOrders(sorted); err != nil {
		return nil, err
	}

	t := engine
	for i := len(sorted) - 1; i >= 0; i-- {
		next := sorted[i].Wrap(t)
		if isNilTransport(next) {
			return nil, &ConfigError{
				Field:  "Filter",
				Reason: fmt.Sprintf("filter %q wraps to a nil Transport", sorted[i].Name()),
			}
		}

		t = next
	}

	return t, nil
}

// NewChain returns the Transport that sends each request through filters, placed by Order, and
// then engine. It is a Chain with each of filters added in turn, then built.
func NewChain(engine Transport, filters ...Filter) (Transport, error) {
	var c Chain

	for _, f := range filters {
		c.Add(f)
	}

	return c.Build(engine)
}

// isNilTransport reports whether t is a nil interface or holds a nil TransportFunc, a nil
// *Engine or a nil *http.Transport, which would panic at the first RoundTrip. Other typed nils are not detected.
func isNilTransport(t Transport) bool {
	switch v := t.(type) {
	case nil:
		return true
	case TransportFunc:
		return v == nil
	case *Engine:
		return v == nil
	case *http.Transport:
		return v == nil
	default:
		return false
	}
}

// checkOrders returns a *DuplicateOrderError for the lowest order that more than one Filter of
// sorted holds while one of them does not share it. sorted is in chain order, so the Filters of
// one order are adjacent and in the sequence they were added.
func checkOrders(sorted []Filter) error {
	for start := 0; start < len(sorted); {
		end := start + 1
		for end < len(sorted) && sorted[end].Order() == sorted[start].Order() {
			end++
		}

		if group := sorted[start:end]; len(group) > 1 && slices.ContainsFunc(group, sharesNot) {
			names := make([]string, len(group))
			for i, f := range group {
				names[i] = f.Name()
			}

			return &DuplicateOrderError{Order: group[0].Order(), Names: names}
		}

		start = end
	}

	return nil
}

// sharesNot reports whether f refuses another Filter on its order.
func sharesNot(f Filter) bool {
	s, ok := f.(OrderSharer)

	return !ok || !s.SharesOrder()
}
