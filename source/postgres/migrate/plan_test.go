package migrate

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"
)

// fakeLedger is a Migration ledger held in memory.
type fakeLedger struct {
	records []Record
}

func (l *fakeLedger) applied(context.Context) ([]Record, error) {
	return slices.Clone(l.records), nil
}

func (l *fakeLedger) record(_ context.Context, m Migration) error {
	l.records = append(l.records, Record{Version: m.Version, Name: m.Name, Checksum: m.Checksum, AppliedAt: time.Now()})

	return nil
}

var _ ledger = (*fakeLedger)(nil)

func migration(version int64, name, checksum string) Migration {
	return Migration{Version: version, Name: name, Checksum: checksum}
}

func TestPlan(t *testing.T) {
	t.Parallel()

	files := []Migration{migration(1, "a", "ca"), migration(2, "b", "cb"), migration(3, "c", "cc")}

	tests := []struct {
		name    string
		files   []Migration
		applied []Migration
		pending []int64
		drifts  []Drift
	}{
		{
			name:    "nothing applied",
			files:   files,
			pending: []int64{1, 2, 3},
		},
		{
			name:    "some applied",
			files:   files,
			applied: files[:2],
			pending: []int64{3},
		},
		{
			name:    "all applied",
			files:   files,
			applied: files,
		},
		{
			name: "no files",
		},
		{
			name:    "checksum mismatch",
			files:   files,
			applied: []Migration{files[0], migration(2, "b", "changed")},
			drifts:  []Drift{{Kind: ChecksumMismatch, Version: 2, Name: "b"}},
		},
		{
			name:    "missing file",
			files:   files[1:],
			applied: files[:2],
			drifts:  []Drift{{Kind: MissingFile, Version: 1, Name: "a"}},
		},
		{
			name:    "pending below highest applied",
			files:   files,
			applied: []Migration{files[0], files[2]},
			drifts:  []Drift{{Kind: OutOfOrder, Version: 2, Name: "b"}},
		},
		{
			name:    "every kind",
			files:   []Migration{files[0], migration(2, "b", "changed"), files[2], migration(4, "d", "cd")},
			applied: []Migration{migration(0, "z", "cz"), files[1], migration(5, "e", "ce")},
			drifts: []Drift{
				{Kind: MissingFile, Version: 0, Name: "z"},
				{Kind: OutOfOrder, Version: 1, Name: "a"},
				{Kind: ChecksumMismatch, Version: 2, Name: "b"},
				{Kind: OutOfOrder, Version: 3, Name: "c"},
				{Kind: OutOfOrder, Version: 4, Name: "d"},
				{Kind: MissingFile, Version: 5, Name: "e"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			l := &fakeLedger{}

			for _, m := range tt.applied {
				if err := l.record(ctx, m); err != nil {
					t.Fatalf("record() error = %v", err)
				}
			}

			applied, err := l.applied(ctx)
			if err != nil {
				t.Fatalf("applied() error = %v", err)
			}

			pending, err := plan(tt.files, applied)

			if tt.drifts != nil {
				var de *DriftError
				if !errors.As(err, &de) {
					t.Fatalf("plan() error = %v, want *DriftError", err)
				}

				if !slices.Equal(de.Drifts, tt.drifts) {
					t.Fatalf("drifts = %+v, want %+v", de.Drifts, tt.drifts)
				}

				if pending != nil {
					t.Fatalf("plan() pending = %+v alongside drift, want none", pending)
				}

				return
			}

			if err != nil {
				t.Fatalf("plan() error = %v", err)
			}

			versions := make([]int64, 0, len(pending))
			for _, m := range pending {
				versions = append(versions, m.Version)
			}

			if !slices.Equal(versions, tt.pending) && (len(versions) != 0 || len(tt.pending) != 0) {
				t.Fatalf("pending = %v, want %v", versions, tt.pending)
			}
		})
	}
}

// plan orders what is pending by version whatever order the Migrations are given in, and reports a
// pending version out of order only when it is below an applied one. The versions below zero, which
// no file name yields, reach the comparison with nothing applied, the lowest int64 included, and
// with a pending version between the highest applied one and -1.
func TestPlanOrdersPendingAndFlagsOnlyVersionsBelowTheHighestApplied(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		files   []Migration
		applied []Record
		pending []int64
	}{
		{
			name:    "unsorted, nothing applied",
			files:   []Migration{migration(3, "c", "cc"), migration(1, "a", "ca"), migration(2, "b", "cb")},
			pending: []int64{1, 2, 3},
		},
		{
			name:    "unsorted, some applied",
			files:   []Migration{migration(5, "e", "ce"), migration(1, "a", "ca"), migration(4, "d", "cd")},
			applied: []Record{{Version: 1, Name: "a", Checksum: "ca"}},
			pending: []int64{4, 5},
		},
		{
			name:    "below zero, nothing applied",
			files:   []Migration{migration(-1, "b", "cb"), migration(math.MinInt64, "a", "ca")},
			pending: []int64{math.MinInt64, -1},
		},
		{
			name:    "below zero, above the applied",
			files:   []Migration{migration(-5, "a", "ca"), migration(-2, "b", "cb")},
			applied: []Record{{Version: -5, Name: "a", Checksum: "ca"}},
			pending: []int64{-2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			pending, err := plan(tt.files, tt.applied)
			if err != nil {
				t.Fatalf("plan() error = %v", err)
			}

			versions := make([]int64, 0, len(pending))
			for _, m := range pending {
				versions = append(versions, m.Version)
			}

			if !slices.Equal(versions, tt.pending) {
				t.Fatalf("pending = %v, want %v", versions, tt.pending)
			}
		})
	}
}

func TestDriftErrorNamesEachDrift(t *testing.T) {
	t.Parallel()

	err := &DriftError{Drifts: []Drift{
		{Kind: ChecksumMismatch, Version: 2, Name: "b"},
		{Kind: MissingFile, Version: 3, Name: "c"},
	}}

	const want = "migrate: ledger and files disagree: checksum mismatch at 2_b; missing file at 3_c"
	if got := err.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}
