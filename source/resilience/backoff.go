package resilience

import (
	"crypto/rand"
	"encoding/binary"
	"math"
	"time"
)

// backoffPolicy is the Policy name a Backoff constructor gives the *ConfigError it returns.
const backoffPolicy = "backoff"

// Backoff computes how long a retry policy waits before the next attempt.
type Backoff interface {
	// Delay returns the wait that follows a failed attempt. attempt is the number of the attempt
	// that failed, counted from 1. The result is never negative.
	Delay(attempt int) time.Duration
}

// JitterKind says how WithJitter spreads a delay. It is an open set of values; WithJitter rejects
// one it does not know.
type JitterKind string

const (
	// JitterFull picks a delay uniformly from [0, d), where d is the wrapped backoff's delay.
	JitterFull JitterKind = "full"

	// JitterEqual picks a delay uniformly from [d/2, d), keeping at least half of the wrapped
	// backoff's delay.
	JitterEqual JitterKind = "equal"
)

// maxDelay is the delay an ExponentialBackoff saturates at: 1023ns below the largest
// time.Duration, the greatest value under 2^63 that a float64 holds, so the conversion from float64
// cannot overflow.
const maxDelay = time.Duration(math.MaxInt64 - 1023)

type fixedBackoff struct{ d time.Duration }

func (b fixedBackoff) Delay(int) time.Duration { return b.d }

// FixedBackoff returns a Backoff that waits d after every attempt. It returns a *ConfigError when
// d is negative.
func FixedBackoff(d time.Duration) (Backoff, error) {
	if d < 0 {
		return nil, NewConfigError(backoffPolicy, "delay", "delay "+d.String()+" is negative")
	}
	return fixedBackoff{d: d}, nil
}

type exponentialBackoff struct {
	initial    time.Duration
	multiplier float64
	max        time.Duration
}

// Delay returns initial * multiplier^(attempt-1), capped at max when max is positive. The result
// saturates at maxDelay instead of overflowing.
func (b exponentialBackoff) Delay(attempt int) time.Duration {
	if b.initial == 0 {
		return 0
	}
	exponent := float64(max(attempt, 1) - 1)

	// min saturates at maxDelay, the largest delay a float64 converts to a time.Duration exactly;
	// +Inf, which math.Pow returns once the product no longer fits a float64, takes the same cap.
	d := time.Duration(min(float64(b.initial)*math.Pow(b.multiplier, exponent), float64(maxDelay)))
	if b.max > 0 {
		return min(d, b.max)
	}
	return d
}

// ExponentialBackoff returns a Backoff whose delay after attempt n is initial * multiplier^(n-1),
// at most max. A max of zero leaves the delay uncapped, and the arithmetic saturates a little below
// the largest time.Duration, 292 years, instead of overflowing. It returns a *ConfigError when
// initial or max is negative or multiplier is below 1, not finite or not a number.
func ExponentialBackoff(initial time.Duration, multiplier float64, max time.Duration) (Backoff, error) {
	if initial < 0 {
		return nil, NewConfigError(backoffPolicy, "initial", "initial "+initial.String()+" is negative")
	}
	if !(multiplier >= 1) || math.IsInf(multiplier, 1) {
		return nil, NewConfigError(backoffPolicy, "multiplier", "multiplier is not a finite number of at least 1")
	}
	if max < 0 {
		return nil, NewConfigError(backoffPolicy, "max", "max "+max.String()+" is negative")
	}
	return exponentialBackoff{initial: initial, multiplier: multiplier, max: max}, nil
}

type jitterBackoff struct {
	inner  Backoff
	kind   JitterKind
	random func() float64
}

// Delay spreads the wrapped backoff's delay. The random source is clamped into [0, 1) so that a
// misbehaving source never lengthens a delay or makes it negative.
func (b jitterBackoff) Delay(attempt int) time.Duration {
	d := max(b.inner.Delay(attempt), 0)
	r := b.random()
	switch {
	case !(r > 0):
		r = 0
	case r >= 1:
		r = math.Nextafter(1, 0)
	}

	if b.kind == JitterEqual {
		half := d / 2
		return half + time.Duration(r*float64(half))
	}
	return time.Duration(r * float64(d))
}

// WithJitter returns a Backoff that spreads the delays of b by kind, drawing from random, a source
// of values in [0, 1); a value outside that range is clamped into it. A nil random draws from
// crypto/rand. It returns a *ConfigError when b is nil or kind is not JitterFull or
// JitterEqual.
func WithJitter(b Backoff, kind JitterKind, random func() float64) (Backoff, error) {
	if b == nil {
		return nil, NewConfigError(backoffPolicy, "backoff", "backoff is nil")
	}
	if kind != JitterFull && kind != JitterEqual {
		return nil, NewConfigError(backoffPolicy, "kind", "unknown jitter kind "+string(kind))
	}
	if random == nil {
		random = cryptoFloat64
	}
	return jitterBackoff{inner: b, kind: kind, random: random}, nil
}

// cryptoFloat64 returns a uniform value in [0, 1) read from crypto/rand, the default source of a
// jitter. crypto/rand.Read does not return an error.
func cryptoFloat64() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return unitFloat(binary.BigEndian.Uint64(b[:]))
}

// unitFloat maps u onto [0, 1) with the 53 bits of precision of a float64, so no input reaches 1.
func unitFloat(u uint64) float64 {
	return float64(u>>11) / (1 << 53)
}
