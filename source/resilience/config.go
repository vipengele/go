package resilience

import (
	"sort"
	"time"
)

// TimeoutConfig holds the settings of a timeout policy created by a PolicySet.
type TimeoutConfig struct {
	// Duration is how long a call may run. It is above 0.
	Duration time.Duration
}

// Config is the set of the configuration structs of the policies a PolicySet creates. The kind of
// a policy is the Config type of the modifiers that configure it.
type Config interface {
	TimeoutConfig | RetryConfig | CircuitConfig | RateLimitConfig | BulkheadConfig
}

// kindOf returns the kind of policy that C configures.
func kindOf[C Config]() Kind {
	var zero C
	switch any(zero).(type) {
	case RetryConfig:
		return KindRetry
	case CircuitConfig:
		return KindCircuitBreaker
	case RateLimitConfig:
		return KindRateLimiter
	case TimeoutConfig:
		return KindTimeout
	default:
		return KindBulkhead
	}
}

// modifier changes the configuration struct a pointer to which it is given, whose type is the one
// of the kind the modifier was written for.
type modifier func(cfg any)

// newModifier adapts m, which may be nil, to a modifier. A nil m changes nothing.
func newModifier[C Config](m func(*C)) modifier {
	return func(cfg any) {
		if m != nil {
			m(cfg.(*C))
		}
	}
}

// configs is one complete configuration struct for each kind.
type configs struct {
	retry    RetryConfig
	circuit  CircuitConfig
	rate     RateLimitConfig
	timeout  TimeoutConfig
	bulkhead BulkheadConfig
}

// builtinDefaults returns the configuration a policy takes when no layer changes it.
func builtinDefaults() configs {
	return configs{
		retry: RetryConfig{
			MaxAttempts: 3,
			Backoff: jitterBackoff{
				inner:  exponentialBackoff{initial: 100 * time.Millisecond, multiplier: 2, max: 10 * time.Second},
				kind:   JitterFull,
				random: cryptoFloat64,
			},
		},
		circuit: CircuitConfig{
			FailureRate:   0.5,
			WindowCalls:   20,
			MinCalls:      10,
			OpenFor:       30 * time.Second,
			HalfOpenCalls: 3,
		},
		rate: RateLimitConfig{
			Permits: 100,
			Period:  time.Second,
		},
		timeout:  TimeoutConfig{Duration: 30 * time.Second},
		bulkhead: BulkheadConfig{MaxConcurrent: 10},
	}
}

// layers holds the modifiers of the two configured layers of a PolicySet.
type layers struct {
	byKind map[Kind][]modifier
	byName map[string]map[Kind][]modifier
}

// resolve returns a pointer to the configuration of kind for name after the built-in defaults, the
// kind modifiers and the name modifiers, then the override modifiers, have been applied in that
// order.
func (l *layers) resolve(kind Kind, name string, override []modifier) any {
	d := builtinDefaults()
	var cfg any
	switch kind {
	case KindRetry:
		cfg = &d.retry
	case KindCircuitBreaker:
		cfg = &d.circuit
	case KindRateLimiter:
		cfg = &d.rate
	case KindTimeout:
		cfg = &d.timeout
	default:
		cfg = &d.bulkhead
	}
	for _, m := range l.byKind[kind] {
		m(cfg)
	}
	for _, m := range l.byName[name][kind] {
		m(cfg)
	}
	for _, m := range override {
		m(cfg)
	}
	return cfg
}

// build constructs the policy of kind from cfg, a pointer to its configuration struct, named
// policyName.
func build(kind Kind, policyName string, cfg any, opts []Option) (Policy, error) {
	switch c := cfg.(type) {
	case *RetryConfig:
		return NewRetry(policyName, *c, opts...)
	case *CircuitConfig:
		p, err := NewCircuitBreaker(policyName, *c, opts...)
		if err != nil {
			return nil, err
		}
		return p, nil
	case *RateLimitConfig:
		p, err := NewRateLimiter(policyName, *c, opts...)
		if err != nil {
			return nil, err
		}
		return p, nil
	case *TimeoutConfig:
		return NewTimeout(policyName, c.Duration, opts...)
	case *BulkheadConfig:
		p, err := NewBulkhead(policyName, *c, opts...)
		if err != nil {
			return nil, err
		}
		return p, nil
	}
	return nil, NewConfigError(policyName, "kind", "unknown kind "+string(kind))
}

// policyName returns the name of the policy of kind under name.
func policyName(name string, kind Kind) string {
	return name + "/" + string(kind)
}

// sortedNames returns the configured names in order.
func (l *layers) sortedNames() []string {
	names := make([]string, 0, len(l.byName))
	for n := range l.byName {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
