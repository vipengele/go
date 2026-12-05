package resilience

import (
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
)

func TestBuiltinDefaultsHoldTheDocumentedNumbers(t *testing.T) {
	t.Parallel()

	d := builtinDefaults()

	if d.timeout.Duration != 30*time.Second {
		t.Errorf("timeout = %v, want 30s", d.timeout.Duration)
	}
	if d.retry.MaxAttempts != 3 {
		t.Errorf("retry attempts = %d, want 3", d.retry.MaxAttempts)
	}
	jb, ok := d.retry.Backoff.(jitterBackoff)
	if !ok || jb.kind != JitterFull {
		t.Fatalf("retry backoff = %#v, want full jitter", d.retry.Backoff)
	}
	if eb, ok := jb.inner.(exponentialBackoff); !ok ||
		eb.initial != 100*time.Millisecond || eb.multiplier != 2 || eb.max != 10*time.Second {
		t.Errorf("retry backoff inner = %#v, want exponential 100ms x2 cap 10s", jb.inner)
	}

	c := d.circuit
	if c.FailureRate != 0.5 || c.WindowCalls != 20 || c.WindowTime != 0 || c.MinCalls != 10 ||
		c.OpenFor != 30*time.Second || c.HalfOpenCalls != 3 || c.FailurePredicate != nil {
		t.Errorf("circuit = %+v, want 50%% over 20 calls, min 10, open 30s, 3 half-open", c)
	}
	if want := (RateLimitConfig{Permits: 100, Period: time.Second}); d.rate != want {
		t.Errorf("rate limiter = %+v, want %+v", d.rate, want)
	}
	if want := (BulkheadConfig{MaxConcurrent: 10}); d.bulkhead != want {
		t.Errorf("bulkhead = %+v, want %+v", d.bulkhead, want)
	}
}

func TestBuiltinDefaultsPassTheConstructors(t *testing.T) {
	t.Parallel()

	var l layers
	for _, kind := range pipelineOrder() {
		if _, err := build("x/"+string(kind), l.resolve(kind, "x", nil), nil); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestResolveAppliesTheLayersInOrder(t *testing.T) {
	t.Parallel()

	l := layers{
		byKind: map[Kind][]modifier{KindRateLimiter: {
			newModifier(func(c *RateLimitConfig) { c.Burst = 5; c.Permits = 7 }),
			newModifier(func(c *RateLimitConfig) { c.Permits = 8 }),
		}},
		byName: map[string]map[Kind][]modifier{"a": {KindRateLimiter: {
			newModifier(func(c *RateLimitConfig) { c.Burst = 0; c.Period = time.Minute }),
		}}},
	}
	override := []modifier{newModifier(func(c *RateLimitConfig) { c.MaxWait = time.Second })}

	tests := []struct {
		name     string
		resolved string
		override []modifier
		want     RateLimitConfig
	}{
		{"kind layer only", "b", nil, RateLimitConfig{Permits: 8, Period: time.Second, Burst: 5}},
		{"a zero of the name layer beats the kind layer", "a", nil, RateLimitConfig{Permits: 8, Period: time.Minute}},
		{"the override applies last", "a", override, RateLimitConfig{Permits: 8, Period: time.Minute, MaxWait: time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := *l.resolve(KindRateLimiter, tt.resolved, tt.override).(*RateLimitConfig)
			if got != tt.want {
				t.Errorf("resolved = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestNilModifierChangesNothing(t *testing.T) {
	t.Parallel()

	l := layers{byKind: map[Kind][]modifier{KindTimeout: {newModifier[TimeoutConfig](nil)}}}
	got := *l.resolve(KindTimeout, "x", nil).(*TimeoutConfig)
	if got != builtinDefaults().timeout {
		t.Errorf("resolved = %+v, want the built-in default", got)
	}
}

func TestBuildRejectsAnInvalidConfigOfEveryKind(t *testing.T) {
	t.Parallel()

	for _, kind := range pipelineOrder() {
		l := layers{byName: map[string]map[Kind][]modifier{"x": {kind: {invalidate(kind)}}}}
		if p, err := build("x/"+string(kind), l.resolve(kind, "x", nil), nil); err == nil || p != nil {
			t.Errorf("%s: build = %v, %v; want a *ConfigError and no policy", kind, p, err)
		}
	}
}

// invalidate returns a modifier that makes the configuration of kind invalid.
func invalidate(kind Kind) modifier {
	return func(cfg any) {
		switch c := cfg.(type) {
		case *RetryConfig:
			c.MaxAttempts = 0
		case *CircuitConfig:
			c.MinCalls = 0
		case *RateLimitConfig:
			c.Permits = 0
		case *TimeoutConfig:
			c.Duration = 0
		case *BulkheadConfig:
			c.MaxConcurrent = 0
		}
	}
}

func TestPipelineCreatesNothingWhenAMemberCannotBeBuilt(t *testing.T) {
	t.Parallel()

	// A set that NewPolicySet would refuse: the second member's configuration is invalid.
	s := &PolicySet{
		clock: clock.System(),
		layers: layers{byName: map[string]map[Kind][]modifier{"x": {
			KindRetry:          {newModifier[RetryConfig](nil)},
			KindCircuitBreaker: {invalidate(KindCircuitBreaker)},
		}}},
		policies: map[policyKey]Policy{},
	}

	if p, err := s.Pipeline("x"); err == nil || p != nil {
		t.Fatalf("Pipeline = %v, %v; want a *ConfigError", p, err)
	}
	if len(s.policies) != 0 {
		t.Errorf("held policies = %d, want none", len(s.policies))
	}
}
