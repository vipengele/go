package httpclient

import (
	"fmt"
	"strings"
)

// A ConfigError is a mistake in how an Engine, a Filter or a chain of them is configured, found
// when it is built and before any request is sent. A caller matches it with errors.As, also when
// it is wrapped.
type ConfigError struct {
	// Field names the setting that is wrong, such as "Timeout".
	Field string

	// Reason says why the setting is refused.
	Reason string
}

// Error describes the refused setting.
func (e *ConfigError) Error() string {
	return fmt.Sprintf("httpclient: invalid configuration: %s: %s", e.Field, e.Reason)
}

// A DuplicateOrderError is the refusal of a chain in which two or more Filters share one order.
// The order fixes where a Filter sits in the chain, so two Filters on the same order leave their
// relative position undefined. A caller matches it with errors.As, also when it is wrapped.
type DuplicateOrderError struct {
	// Order is the order more than one Filter holds.
	Order int

	// Names are the names of the Filters on Order, in the sequence they were added.
	Names []string
}

// Error describes the clash.
func (e *DuplicateOrderError) Error() string {
	return fmt.Sprintf("httpclient: filters %s share order %d", strings.Join(e.Names, ", "), e.Order)
}
