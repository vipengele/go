package resilience

// State is the state of a circuit breaker. Its zero value, "none", is no state: an Event that is
// not a state change carries it.
type State string

const (
	// StateClosed is the state in which calls run and their outcomes are counted.
	StateClosed State = "closed"

	// StateOpen is the state in which calls are refused until the breaker has been open for its
	// configured time.
	StateOpen State = "open"

	// StateHalfOpen is the state in which a limited number of trial calls run and decide whether
	// the breaker closes or opens again.
	StateHalfOpen State = "half-open"

	// StateForcedOpen is the state in which calls are refused until the breaker is reset.
	StateForcedOpen State = "forced-open"
)

// String returns the name of the state, "none" for the zero State.
func (s State) String() string {
	if s == "" {
		return "none"
	}
	return string(s)
}
