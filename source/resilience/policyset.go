package resilience

import (
	"sync"

	"go.vipengele.org/commons/clock"
)

// setPolicy is the name a PolicySet gives itself in the errors it returns.
const setPolicy = "policy set"

// setSettings are what SetOptions change.
type setSettings struct {
	clock     clock.Clock
	listeners []Listener
	layers    layers
}

// SetOption configures a PolicySet. NewPolicySet applies it and validates the result.
type SetOption func(*setSettings)

// WithSetClock sets the clock every policy of the set reads time from and waits on. The default is
// clock.System(). A nil clock makes NewPolicySet return a *ConfigError.
func WithSetClock(c clock.Clock) SetOption {
	return func(s *setSettings) { s.clock = c }
}

// WithSetListener adds l to the listeners of the set, after any added before it. The set forwards
// to them the events of every policy it creates. A nil Listener makes NewPolicySet return a
// *ConfigError.
func WithSetListener(l Listener) SetOption {
	return func(s *setSettings) { s.listeners = append(s.listeners, l) }
}

// WithKindDefaults adds a layer of defaults for every policy of the kind that C configures, above
// the built-in defaults and below the configuration of a name. Modifiers apply in the order they
// were given; a nil m changes nothing. A value m sets, zero included, replaces the lower layers'.
func WithKindDefaults[C Config](m func(*C)) SetOption {
	kind := kindOf[C]()
	mod := newModifier(m)
	return func(s *setSettings) {
		if s.layers.byKind == nil {
			s.layers.byKind = map[Kind][]modifier{}
		}
		s.layers.byKind[kind] = append(s.layers.byKind[kind], mod)
	}
}

// WithNameConfig adds a layer of configuration for the policy of the kind that C configures under
// name, above the defaults of its kind. A nil m changes nothing but still marks the kind as
// configured under name, so Pipeline includes it. An empty name makes NewPolicySet return a
// *ConfigError.
func WithNameConfig[C Config](name string, m func(*C)) SetOption {
	kind := kindOf[C]()
	mod := newModifier(m)
	return func(s *setSettings) {
		if s.layers.byName == nil {
			s.layers.byName = map[string]map[Kind][]modifier{}
		}
		if s.layers.byName[name] == nil {
			s.layers.byName[name] = map[Kind][]modifier{}
		}
		s.layers.byName[name][kind] = append(s.layers.byName[name][kind], mod)
	}
}

type policyKey struct {
	kind Kind
	name string
}

// PolicySet creates policies by kind and name, holds them, and builds pipelines from them. A
// policy's configuration is layered: the built-in defaults of the project, the defaults of its
// kind, the configuration of its name, and the override given when it is first created. Its
// methods are safe for concurrent use.
//
// A policy created for a kind and a name is named "<name>/<kind>", so the Policy of its Events
// and of the refusals it returns identifies it. Every policy of the set gets the set's clock and
// forwards its events to the set's listeners. There is no default set for the process: a program
// creates the sets it needs.
type PolicySet struct {
	clock     clock.Clock
	listeners []Listener
	layers    layers

	mu       sync.Mutex
	policies map[policyKey]Policy
}

// NewPolicySet returns a PolicySet configured by opts. It returns a *ConfigError when an option is
// invalid or when a configuration it can already resolve is: the built-in defaults with the
// modifiers of each kind, and for each name with configuration, the same with the modifiers of
// that name, for each kind configured under it. The override of Get is validated when the policy
// is created.
//
// Built-in defaults: timeout 30s; retry 3 attempts, exponential backoff from 100ms by 2 capped at
// 10s with full jitter; circuit breaker opening at 50% failures over a window of 20 calls once it
// holds 10, open for 30s, 3 half-open calls; rate limiter 100 permits per second with no burst and
// no wait; bulkhead 10 concurrent, no queue. A modifier that sets WindowTime needs nothing else; one
// that sets WindowCalls below MinCalls must also lower MinCalls; a bulkhead modifier that sets
// MaxQueue above 0 must also set MaxWait; a retry modifier that sets Backoff replaces it whole.
func NewPolicySet(opts ...SetOption) (*PolicySet, error) {
	st := setSettings{clock: clock.System()}
	for _, opt := range opts {
		if opt != nil {
			opt(&st)
		}
	}
	if st.clock == nil {
		return nil, NewConfigError(setPolicy, "WithSetClock", "clock is nil")
	}
	for _, l := range st.listeners {
		if l == nil {
			return nil, NewConfigError(setPolicy, "WithSetListener", "listener is nil")
		}
	}
	if _, ok := st.layers.byName[""]; ok {
		return nil, NewConfigError(setPolicy, "WithNameConfig", "name is empty")
	}

	s := &PolicySet{
		clock:     st.clock,
		listeners: st.listeners,
		layers:    st.layers,
		policies:  map[policyKey]Policy{},
	}

	for _, kind := range pipelineOrder() {
		if _, err := s.build(kind, "", nil); err != nil {
			return nil, err
		}
	}
	for _, name := range s.layers.sortedNames() {
		for _, kind := range pipelineOrder() {
			if _, ok := s.layers.byName[name][kind]; !ok {
				continue
			}
			if _, err := s.build(kind, name, nil); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

// build resolves and constructs the policy of kind under name, without holding it.
func (s *PolicySet) build(kind Kind, name string, override []modifier) (Policy, error) {
	cfg := s.layers.resolve(kind, name, override)
	return build(policyName(name, kind), cfg, []Option{WithClock(s.clock), WithListener(s.forward)})
}

// forward sends e to the listeners of the set.
func (s *PolicySet) forward(e Event) {
	Notify(s.listeners, e)
}

// Get returns the policy of the kind that C configures under name, creating it on first use from
// the layered configuration and the optional override. The override modifiers apply last, in the
// order given, and a nil one changes nothing. It returns a *ConfigError when name is empty, when
// the resolved configuration is invalid, or, with Option "override", when the policy already
// exists and an override is given: an override applies to the creation of a policy and nothing
// else. Without an override it returns the policy that exists.
//
// Get does not wrap the policy it returns, so a policy of kind KindCircuitBreaker, KindRateLimiter
// or KindBulkhead may be type-asserted to *CircuitBreaker, *RateLimiter or *Bulkhead.
//
// C is inferred from an override, and written out when there is none:
//
//	p, err := resilience.Get[resilience.RetryConfig](set, "payments")
func Get[C Config](s *PolicySet, name string, override ...func(*C)) (Policy, error) {
	kind := kindOf[C]()
	if name == "" {
		return nil, NewConfigError(setPolicy, "name", "name is empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	key := policyKey{kind: kind, name: name}
	if p, ok := s.policies[key]; ok {
		if len(override) > 0 {
			return nil, NewConfigError(policyName(name, kind), "override", "the policy exists already")
		}
		return p, nil
	}

	mods := make([]modifier, len(override))
	for i, m := range override {
		mods[i] = newModifier(m)
	}
	p, err := s.build(kind, name, mods)
	if err != nil {
		return nil, err
	}
	s.policies[key] = p
	return p, nil
}

// Pipeline returns the policies under name composed in the order retry, circuit breaker, rate
// limiter, timeout, bulkhead, the first outermost. The members are the kinds with configuration
// for name, a nil modifier included, and the kinds already created under it; the defaults of a
// kind alone do not make a member. A member that does not exist is created from its layers, all
// or none: a member that cannot be created creates none. Members are shared between calls; the
// composed policy is built per call. It returns a *ConfigError when name is empty, when no kind
// is a member, or when a member's configuration is invalid.
func (s *PolicySet) Pipeline(name string) (Policy, error) {
	if name == "" {
		return nil, NewConfigError(setPolicy, "name", "name is empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	kinds := s.kinds(name)
	if len(kinds) == 0 {
		return nil, NewConfigError(setPolicy, "name", "no kind is configured or created under "+name)
	}

	members := make([]Policy, len(kinds))
	var created []createdPolicy
	for i, kind := range kinds {
		key := policyKey{kind: kind, name: name}
		if p, ok := s.policies[key]; ok {
			members[i] = p
			continue
		}
		p, err := s.build(kind, name, nil)
		if err != nil {
			return nil, err
		}
		members[i] = p
		created = append(created, createdPolicy{key: key, policy: p})
	}
	for _, c := range created {
		s.policies[c.key] = c.policy
	}
	return Compose(members...)
}

// Kinds returns the kinds Pipeline composes for name, in pipeline order, and creates nothing.
func (s *PolicySet) Kinds(name string) []Kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kinds(name)
}

// kinds returns the kinds configured or created under name, in pipeline order. The caller holds
// the lock.
func (s *PolicySet) kinds(name string) []Kind {
	var kinds []Kind
	for _, kind := range pipelineOrder() {
		_, configured := s.layers.byName[name][kind]
		_, created := s.policies[policyKey{kind: kind, name: name}]
		if configured || created {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// createdPolicy is a policy Pipeline has built and not yet stored.
type createdPolicy struct {
	key    policyKey
	policy Policy
}
