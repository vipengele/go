package resilience

import (
	"context"
	"errors"
	"sync"
	"time"
)

// CircuitConfig holds the settings of a circuit breaker. NewCircuitBreaker validates it.
type CircuitConfig struct {
	// FailureRate is the share of the calls in the window that must have failed for the breaker to
	// open, in (0, 1].
	FailureRate float64

	// WindowCalls selects a window of the last WindowCalls calls. It is at least 1 unless
	// WindowTime is set, and is ignored then.
	WindowCalls int

	// WindowTime selects a window of the calls of the last WindowTime, kept as 10 equal buckets
	// and measured on the breaker's clock. Zero selects the count window.
	WindowTime time.Duration

	// MinCalls is the number of calls the window must hold before the breaker may open. It is at
	// least 1 and, unless WindowTime is set, at most WindowCalls: a count window never holds more.
	MinCalls int

	// OpenFor is how long the breaker stays open before it admits trial calls. It is above 0.
	OpenFor time.Duration

	// HalfOpenCalls is the number of trial calls admitted per half-open period, and the number
	// that must succeed for the breaker to close. It is at least 1.
	HalfOpenCalls int

	// FailurePredicate says whether an attempt that returned an error counts as a failure. A nil
	// FailurePredicate counts every such attempt except a *RefusalError for a reason other than
	// ReasonTimeout, so the local refusals of a pipeline never open the circuit and a timeout
	// does. An attempt it rejects is a success, or is ignored when its error is, or wraps, such a
	// refusal. It never sees a success or the error of a caller's ended context.
	FailurePredicate func(Attempt) bool
}

// CircuitSnapshot is the counts of a circuit breaker at one moment.
type CircuitSnapshot struct {
	// State is the state of the breaker.
	State State

	// Calls and Failures count the outcomes the window holds. The window is emptied when the
	// breaker closes or is reset, and keeps its counts while the breaker is open.
	Calls    int
	Failures int

	// FailureRate is Failures over Calls, zero when the window is empty.
	FailureRate float64

	// Rejected counts the calls the breaker has refused since it was created.
	Rejected int

	// OpenedAt is when the breaker last opened or was forced open; it is the zero time while the
	// breaker has been closed since.
	OpenedAt time.Time

	// HalfOpenInFlight is the number of trial calls running while the breaker is half-open.
	HalfOpenInFlight int
}

// CircuitBreaker is the Policy NewCircuitBreaker returns. Its methods are safe for concurrent use.
type CircuitBreaker struct {
	name string
	cfg  CircuitConfig
	opts Options

	mu         sync.Mutex
	state      State
	generation uint64
	window     window
	openedAt   time.Time
	rejected   int
	inFlight   int // trial calls running, half-open only
	succeeded  int // trial calls that succeeded, half-open only
}

// NewCircuitBreaker returns a *CircuitBreaker, named name, that stops calling its operation while
// the operation fails too often. It returns a *ConfigError when name is empty, when a field of cfg
// is outside the range its documentation gives, naming the field as the option, or when
// NewOptions rejects opts.
//
// The breaker starts closed. While closed it runs every call and records its outcome in a sliding
// window, by call count or by time; it opens once the window holds at least cfg.MinCalls calls and
// the share of failures reaches cfg.FailureRate. While open it refuses every call with a
// *RefusalError for ReasonCircuitOpen, whose RetryAfter is the time left before the breaker admits
// trial calls, and does not call the operation. Once cfg.OpenFor has passed on the clock the
// breaker is half-open: it admits at most cfg.HalfOpenCalls trial calls, in flight or finished,
// and refuses the rest with a RetryAfter of zero. The first trial that fails opens the breaker
// again at once; when cfg.HalfOpenCalls trials have succeeded it closes with an empty window.
//
// The move from open to half-open has no timer. It is evaluated from the clock on the next Do,
// State or Snapshot, which therefore emits its EventCircuitState even when a read caused it.
//
// An outcome the breaker ignores is recorded as neither a success nor a failure, and a trial
// whose outcome is ignored gives its slot back. The outcome of a call whose caller's context ended,
// and whose error is, or wraps, that context's error, is ignored. Any other error is a failure
// when the failure predicate says so. When it does not, whichever predicate that is, an error that
// is, or wraps, a *RefusalError for a reason other than ReasonTimeout is ignored, since a refused
// call says nothing about the operation, and any other error is a success. A panic in the
// operation is a failure that propagates.
// A trial that never returns leaves the breaker half-open, so bound the operation, as the timeout
// policy does in a pipeline. The failure predicate can be replaced for one call with
// WithFailurePredicate.
//
// An outcome that arrives after the breaker opened, closed, was reset or forced open since its
// call was admitted is discarded.
//
// Do emits EventCircuitState on every state change and EventRefused, with the refusal as Err, on
// every refused call, and no other events. Listeners are called after the breaker's lock is
// released, so they may read the breaker.
func NewCircuitBreaker(name string, cfg CircuitConfig, opts ...Option) (*CircuitBreaker, error) {
	if name == "" {
		return nil, NewConfigError(name, "name", "name is empty")
	}
	if err := validateCircuitConfig(name, cfg); err != nil {
		return nil, err
	}
	o, err := NewOptions(name, opts...)
	if err != nil {
		return nil, err
	}

	if cfg.FailurePredicate == nil {
		cfg.FailurePredicate = defaultFailure
	}
	b := &CircuitBreaker{name: name, cfg: cfg, opts: o, state: StateClosed}
	if cfg.WindowTime > 0 {
		b.window = newTimeWindow(o.Clock, cfg.WindowTime)
	} else {
		b.window = newCountWindow(cfg.WindowCalls)
	}
	return b, nil
}

// validateCircuitConfig returns a *ConfigError for the first field of cfg out of range.
func validateCircuitConfig(name string, cfg CircuitConfig) error {
	switch {
	case !(cfg.FailureRate > 0 && cfg.FailureRate <= 1):
		return NewConfigError(name, "FailureRate", "failure rate is not in (0, 1]")
	case cfg.WindowTime < 0:
		return NewConfigError(name, "WindowTime", "window time is negative")
	case cfg.WindowTime == 0 && cfg.WindowCalls < 1:
		return NewConfigError(name, "WindowCalls", "window calls is below 1 and no window time is set")
	case cfg.MinCalls < 1:
		return NewConfigError(name, "MinCalls", "min calls is below 1")
	case cfg.WindowTime == 0 && cfg.MinCalls > cfg.WindowCalls:
		return NewConfigError(name, "MinCalls", "min calls is above window calls and no window time is set")
	case cfg.OpenFor <= 0:
		return NewConfigError(name, "OpenFor", "open for is not positive")
	case cfg.HalfOpenCalls < 1:
		return NewConfigError(name, "HalfOpenCalls", "half-open calls is below 1")
	}
	return nil
}

// defaultFailure counts every failed attempt except a refusal for a reason other than
// ReasonTimeout.
func defaultFailure(a Attempt) bool {
	return retryable(a.Err)
}

// Name returns the name the breaker was created with.
func (b *CircuitBreaker) Name() string { return b.name }

// State returns the state of the breaker, moving it from open to half-open first when its time
// has passed.
func (b *CircuitBreaker) State() State {
	b.mu.Lock()
	events := b.advance(b.opts.Clock.Now())
	state := b.state
	b.mu.Unlock()

	b.emit(events)
	return state
}

// Snapshot returns the counts of the breaker, moving it from open to half-open first when its time
// has passed.
func (b *CircuitBreaker) Snapshot() CircuitSnapshot {
	b.mu.Lock()
	events := b.advance(b.opts.Clock.Now())
	calls, failures := b.window.counts()
	s := CircuitSnapshot{
		State:            b.state,
		Calls:            calls,
		Failures:         failures,
		Rejected:         b.rejected,
		OpenedAt:         b.openedAt,
		HalfOpenInFlight: b.inFlight,
	}
	b.mu.Unlock()

	if calls > 0 {
		s.FailureRate = float64(failures) / float64(calls)
	}
	b.emit(events)
	return s
}

// Reset closes the breaker and empties its window, whatever state it is in, with one
// EventCircuitState from the state the breaker holds. Outcomes of calls
// admitted before it are discarded.
func (b *CircuitBreaker) Reset() {
	b.mu.Lock()
	now := b.opts.Clock.Now()
	events := b.enter(nil, StateClosed, now)
	b.mu.Unlock()

	b.emit(events)
}

// ForceOpen opens the breaker and keeps it open, refusing every call with a RetryAfter of zero,
// until Reset. Outcomes of calls admitted before it are discarded.
func (b *CircuitBreaker) ForceOpen() {
	b.mu.Lock()
	now := b.opts.Clock.Now()
	events := b.enter(nil, StateForcedOpen, now)
	b.mu.Unlock()

	b.emit(events)
}

// Do calls op once when the breaker admits the call, and returns its error unchanged, or returns a
// *RefusalError for ReasonCircuitOpen without calling op.
func (b *CircuitBreaker) Do(ctx context.Context, op func(context.Context) error) error {
	opCtx, predicate := circuitOverride(ctx, b.cfg.FailurePredicate)
	clk := b.opts.Clock

	started := clk.Now()
	b.mu.Lock()
	events := b.advance(started)
	refusal := b.admit(started)
	generation := b.generation
	if refusal != nil {
		b.rejected++
		events = append(events, Event{
			Policy: b.name, Kind: EventRefused, Err: refusal, Time: started,
		})
	}
	b.mu.Unlock()

	b.emit(events)
	if refusal != nil {
		return refusal
	}

	// settled is false while the outcome is unrecorded, so a panic in op or in the predicate is
	// recorded as a failure by the deferred call and then propagates.
	settled := false
	defer func() {
		if !settled {
			b.record(generation, outcomeFailure)
		}
	}()

	err := op(opCtx)
	attempt := Attempt{Number: 1, Err: err, Duration: clk.Now().Sub(started)}

	var outcome outcome
	switch {
	case err == nil:
		outcome = outcomeSuccess
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		outcome = outcomeIgnored
	case predicate(attempt):
		outcome = outcomeFailure
	case !retryable(err): // a refusal other than a timeout
		outcome = outcomeIgnored
	default:
		outcome = outcomeSuccess
	}
	settled = true
	b.record(generation, outcome)
	return err
}

// outcome is how a finished call counts toward the breaker.
type outcome int

const (
	outcomeSuccess outcome = iota
	outcomeFailure
	outcomeIgnored
)

// admit decides, under the lock and after advance, whether a call may run. It returns the refusal
// when it may not, and otherwise takes a trial slot when the breaker is half-open.
func (b *CircuitBreaker) admit(now time.Time) *RefusalError {
	refusal := NewRefusal(b.name, ReasonCircuitOpen)
	switch b.state {
	case StateOpen:
		refusal.RetryAfter = b.openedAt.Add(b.cfg.OpenFor).Sub(now)
		return refusal
	case StateForcedOpen:
		return refusal
	case StateHalfOpen:
		if b.inFlight+b.succeeded >= b.cfg.HalfOpenCalls {
			return refusal
		}
		b.inFlight++
	}
	return nil
}

// record applies the outcome of a call admitted in generation, and emits the events it causes. An
// outcome of an earlier generation is discarded.
func (b *CircuitBreaker) record(generation uint64, o outcome) {
	b.mu.Lock()
	now := b.opts.Clock.Now()
	var events []Event
	if generation == b.generation {
		events = b.apply(o, now)
	}
	b.mu.Unlock()

	b.emit(events)
}

// apply updates the state for the outcome of a call of the current generation.
func (b *CircuitBreaker) apply(o outcome, now time.Time) []Event {
	switch b.state {
	case StateClosed:
		if o == outcomeIgnored {
			return nil
		}
		b.window.record(o == outcomeFailure)
		calls, failures := b.window.counts()
		if calls >= b.cfg.MinCalls && float64(failures)/float64(calls) >= b.cfg.FailureRate {
			return b.enter(nil, StateOpen, now)
		}
	case StateHalfOpen:
		b.inFlight--
		switch o {
		case outcomeFailure:
			return b.enter(nil, StateOpen, now)
		case outcomeSuccess:
			b.succeeded++
			if b.succeeded >= b.cfg.HalfOpenCalls {
				return b.enter(nil, StateClosed, now)
			}
		}
	}
	return nil
}

// advance moves an open breaker whose time has passed to half-open, and returns the event of the
// move.
func (b *CircuitBreaker) advance(now time.Time) []Event {
	if b.state == StateOpen && !now.Before(b.openedAt.Add(b.cfg.OpenFor)) {
		return b.enter(nil, StateHalfOpen, now)
	}
	return nil
}

// enter sets the state of the breaker to the given one, under the lock, and appends the event of the change to
// events. Every entry to open, closed or forced-open starts a new generation, so the outcomes of
// calls admitted before it are discarded. Entering the state the breaker is in changes nothing but
// the generation and, for closed, the window.
func (b *CircuitBreaker) enter(events []Event, to State, now time.Time) []Event {
	from := b.state
	b.state = to
	b.inFlight, b.succeeded = 0, 0

	switch to {
	case StateOpen, StateForcedOpen:
		b.generation++
		b.openedAt = now
	case StateClosed:
		b.generation++
		b.window.reset()
		b.openedAt = time.Time{}
	}

	if from == to {
		return events
	}
	return append(events, Event{
		Policy:        b.name,
		Kind:          EventCircuitState,
		PreviousState: from,
		State:         to,
		Time:          now,
	})
}

// emit gives events to the listeners, in order. It runs with the lock released.
func (b *CircuitBreaker) emit(events []Event) {
	for _, e := range events {
		b.opts.Notify(e)
	}
}
