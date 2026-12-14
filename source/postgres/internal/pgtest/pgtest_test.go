package pgtest

import (
	"testing"
)

// recorder is a testing.TB that records Helper and Skipf instead of acting on them, so a skip is
// observed without the test that observes it being skipped.
type recorder struct {
	testing.TB

	helped  bool
	skipped bool
}

func (r *recorder) Helper() { r.helped = true }

func (r *recorder) Skipf(string, ...any) { r.skipped = true }

func TestURLs(t *testing.T) {
	const (
		direct = "postgres://direct.example/app"
		pooled = "postgres://pooled.example/app"
	)

	for name, tc := range map[string]struct {
		direct, pooled string
		wantSkip       bool
	}{
		"both set":    {direct, pooled, false},
		"only direct": {direct, "", true},
		"only pooled": {"", pooled, true},
		"neither":     {"", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(DirectEnv, tc.direct)
			t.Setenv(PooledEnv, tc.pooled)

			r := &recorder{TB: t}

			gotDirect, gotPooled := URLs(r)
			if r.skipped != tc.wantSkip {
				t.Fatalf("URLs skipped = %t, want %t", r.skipped, tc.wantSkip)
			}

			if !r.helped {
				t.Fatal("URLs did not call Helper")
			}

			if gotDirect != tc.direct || gotPooled != tc.pooled {
				t.Fatalf("URLs = %q, %q, want %q, %q", gotDirect, gotPooled, tc.direct, tc.pooled)
			}
		})
	}
}
