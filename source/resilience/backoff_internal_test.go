package resilience

import (
	"math"
	"testing"
)

func TestUnitFloatStaysWithinTheUnitInterval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   uint64
		want float64
	}{
		{"zero", 0, 0},
		{"half", 1 << 63, 0.5},
		{"quarter", 1 << 62, 0.25},
		{"low bits are dropped", 1<<11 - 1, 0},
		{"lowest kept bit", 1 << 11, 1.0 / (1 << 53)},
		{"largest", math.MaxUint64, 1 - 1.0/(1<<53)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := unitFloat(tt.in); got != tt.want {
				t.Errorf("unitFloat(%#x) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestCryptoFloat64StaysWithinTheUnitInterval(t *testing.T) {
	t.Parallel()

	distinct := map[float64]bool{}
	for range 200 {
		got := cryptoFloat64()
		if got < 0 || got >= 1 {
			t.Fatalf("cryptoFloat64() = %v, want within [0, 1)", got)
		}
		distinct[got] = true
	}
	if len(distinct) < 100 {
		t.Errorf("cryptoFloat64() gave %d distinct values in 200 draws, want a spread", len(distinct))
	}
}
