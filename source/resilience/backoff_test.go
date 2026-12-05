package resilience_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"go.vipengele.org/resilience"
)

// maxDelay is the delay an exponential backoff saturates at.
const maxDelay = time.Duration(math.MaxInt64 - 1023)

func wantBackoffConfigError(t *testing.T, err error, option string) {
	t.Helper()

	var ce *resilience.ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want a *ConfigError", err)
	}
	if ce.Policy != "backoff" || ce.Option != option {
		t.Errorf("config error = %+v, want policy backoff, option %s", ce, option)
	}
}

// mustBackoff returns a function that unwraps the result of a Backoff constructor, so a call reads
// mustBackoff(t)(resilience.FixedBackoff(d)).
func mustBackoff(t *testing.T) func(resilience.Backoff, error) resilience.Backoff {
	t.Helper()

	return func(b resilience.Backoff, err error) resilience.Backoff {
		t.Helper()

		if err != nil {
			t.Fatalf("constructor: %v", err)
		}
		return b
	}
}

func TestFixedBackoff(t *testing.T) {
	t.Parallel()

	b := mustBackoff(t)(resilience.FixedBackoff(250 * time.Millisecond))
	for _, attempt := range []int{1, 2, 10, 1000} {
		if got := b.Delay(attempt); got != 250*time.Millisecond {
			t.Errorf("Delay(%d) = %v, want 250ms", attempt, got)
		}
	}

	zero := mustBackoff(t)(resilience.FixedBackoff(0))
	if got := zero.Delay(1); got != 0 {
		t.Errorf("zero backoff Delay(1) = %v, want 0", got)
	}
}

func TestFixedBackoffRejectsANegativeDelay(t *testing.T) {
	t.Parallel()

	b, err := resilience.FixedBackoff(-time.Second)
	wantBackoffConfigError(t, err, "delay")
	if b != nil {
		t.Errorf("backoff = %v, want nil alongside an error", b)
	}
}

func TestExponentialBackoffDelays(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		initial    time.Duration
		multiplier float64
		max        time.Duration
		attempt    int
		want       time.Duration
	}{
		{"first attempt is the initial delay", 100 * time.Millisecond, 2, 0, 1, 100 * time.Millisecond},
		{"second attempt multiplies once", 100 * time.Millisecond, 2, 0, 2, 200 * time.Millisecond},
		{"fourth attempt multiplies three times", 100 * time.Millisecond, 2, 0, 4, 800 * time.Millisecond},
		{"fractional multiplier", 100 * time.Millisecond, 1.5, 0, 3, 225 * time.Millisecond},
		{"multiplier of one is fixed", time.Second, 1, 0, 9, time.Second},
		{"cap applies", 100 * time.Millisecond, 2, 500 * time.Millisecond, 4, 500 * time.Millisecond},
		{"below the cap is unchanged", 100 * time.Millisecond, 2, 500 * time.Millisecond, 3, 400 * time.Millisecond},
		{"zero initial stays zero", 0, 2, 0, 50, 0},
		{"attempt below 1 is the first", time.Second, 2, 0, 0, time.Second},
		{"overflow saturates", time.Second, 10, 0, 100, maxDelay},
		{"overflow saturates under a cap", time.Second, 10, time.Hour, 100, time.Hour},
		{"result of exactly 2^63 saturates", 1 << 62, 2, 0, 2, maxDelay},
		{"huge attempt saturates", time.Second, 2, 0, math.MaxInt32, maxDelay},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			b := mustBackoff(t)(resilience.ExponentialBackoff(tt.initial, tt.multiplier, tt.max))
			if got := b.Delay(tt.attempt); got != tt.want {
				t.Errorf("Delay(%d) = %v, want %v", tt.attempt, got, tt.want)
			}
		})
	}
}

func TestExponentialBackoffNeverDecreasesOrOverflows(t *testing.T) {
	t.Parallel()

	b := mustBackoff(t)(resilience.ExponentialBackoff(time.Second, 3, 0))
	prev := time.Duration(0)
	for attempt := 1; attempt <= 200; attempt++ {
		got := b.Delay(attempt)
		if got < prev {
			t.Fatalf("Delay(%d) = %v after %v, want a non-decreasing delay", attempt, got, prev)
		}
		prev = got
	}
}

func TestExponentialBackoffRejectsInvalidArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		initial    time.Duration
		multiplier float64
		max        time.Duration
		wantOption string
	}{
		{"negative initial", -time.Second, 2, 0, "initial"},
		{"multiplier below one", time.Second, 0.5, 0, "multiplier"},
		{"negative multiplier", time.Second, -2, 0, "multiplier"},
		{"NaN multiplier", time.Second, math.NaN(), 0, "multiplier"},
		{"infinite multiplier", time.Second, math.Inf(1), 0, "multiplier"},
		{"negative max", time.Second, 2, -time.Second, "max"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			b, err := resilience.ExponentialBackoff(tt.initial, tt.multiplier, tt.max)
			wantBackoffConfigError(t, err, tt.wantOption)
			if b != nil {
				t.Errorf("backoff = %v, want nil alongside an error", b)
			}
		})
	}
}

func TestWithJitterBounds(t *testing.T) {
	t.Parallel()

	const base = 800 * time.Millisecond
	tests := []struct {
		name   string
		kind   resilience.JitterKind
		random float64
		want   time.Duration
	}{
		{"full at zero", resilience.JitterFull, 0, 0},
		{"full at half", resilience.JitterFull, 0.5, 400 * time.Millisecond},
		{"full below one", resilience.JitterFull, 0.75, 600 * time.Millisecond},
		{"equal at zero", resilience.JitterEqual, 0, 400 * time.Millisecond},
		{"equal at half", resilience.JitterEqual, 0.5, 600 * time.Millisecond},
		{"equal at three quarters", resilience.JitterEqual, 0.75, 700 * time.Millisecond},
		{"full negative clamps to zero", resilience.JitterFull, -3, 0},
		{"full NaN clamps to zero", resilience.JitterFull, math.NaN(), 0},
		{"equal negative clamps to zero", resilience.JitterEqual, -0.5, 400 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			inner := mustBackoff(t)(resilience.FixedBackoff(base))
			b := mustBackoff(t)(resilience.WithJitter(inner, tt.kind, func() float64 { return tt.random }))
			if got := b.Delay(1); got != tt.want {
				t.Errorf("Delay(1) = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWithJitterClampsAnOutOfRangeSourceBelowTheDelay(t *testing.T) {
	t.Parallel()

	const base = 800 * time.Millisecond
	for _, kind := range []resilience.JitterKind{resilience.JitterFull, resilience.JitterEqual} {
		for _, random := range []float64{1, 2.5, math.Inf(1)} {
			inner := mustBackoff(t)(resilience.FixedBackoff(base))
			b := mustBackoff(t)(resilience.WithJitter(inner, kind, func() float64 { return random }))
			got := b.Delay(1)
			if got >= base || got < base/2 {
				t.Errorf("%s jitter with source %v: Delay(1) = %v, want within [%v, %v)", kind, random, got, base/2, base)
			}
		}
	}
}

func TestWithJitterOfAHugeDelayStaysWithinIt(t *testing.T) {
	t.Parallel()

	huge := time.Duration(math.MaxInt64)
	for _, kind := range []resilience.JitterKind{resilience.JitterFull, resilience.JitterEqual} {
		inner := mustBackoff(t)(resilience.FixedBackoff(huge))
		b := mustBackoff(t)(resilience.WithJitter(inner, kind, func() float64 { return 0.999999999 }))
		if got := b.Delay(1); got < 0 || got > huge {
			t.Errorf("%s jitter of the largest delay = %v, want within [0, %v]", kind, got, huge)
		}
	}
}

func TestWithJitterOfAZeroDelayIsZero(t *testing.T) {
	t.Parallel()

	inner := mustBackoff(t)(resilience.FixedBackoff(0))
	b := mustBackoff(t)(resilience.WithJitter(inner, resilience.JitterFull, func() float64 { return 0.9 }))
	if got := b.Delay(1); got != 0 {
		t.Errorf("Delay(1) = %v, want 0", got)
	}
}

func TestWithJitterDefaultSourceStaysInBounds(t *testing.T) {
	t.Parallel()

	inner := mustBackoff(t)(resilience.FixedBackoff(time.Second))
	b := mustBackoff(t)(resilience.WithJitter(inner, resilience.JitterEqual, nil))
	for range 200 {
		if got := b.Delay(1); got < time.Second/2 || got >= time.Second {
			t.Fatalf("Delay(1) = %v, want within [500ms, 1s)", got)
		}
	}
}

func TestWithJitterFollowsTheWrappedBackoff(t *testing.T) {
	t.Parallel()

	inner := mustBackoff(t)(resilience.ExponentialBackoff(100*time.Millisecond, 2, 0))
	b := mustBackoff(t)(resilience.WithJitter(inner, resilience.JitterFull, func() float64 { return 0.5 }))
	for attempt, want := range []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond} {
		if got := b.Delay(attempt + 1); got != want {
			t.Errorf("Delay(%d) = %v, want %v", attempt+1, got, want)
		}
	}
}

func TestWithJitterRejectsInvalidArguments(t *testing.T) {
	t.Parallel()

	fixed := mustBackoff(t)(resilience.FixedBackoff(time.Second))
	tests := []struct {
		name       string
		inner      resilience.Backoff
		kind       resilience.JitterKind
		wantOption string
	}{
		{"nil backoff", nil, resilience.JitterFull, "backoff"},
		{"unknown kind", fixed, resilience.JitterKind("wobble"), "kind"},
		{"empty kind", fixed, "", "kind"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			b, err := resilience.WithJitter(tt.inner, tt.kind, nil)
			wantBackoffConfigError(t, err, tt.wantOption)
			if b != nil {
				t.Errorf("backoff = %v, want nil alongside an error", b)
			}
		})
	}
}
