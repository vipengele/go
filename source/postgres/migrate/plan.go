package migrate

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// A DriftKind is a way the Migration ledger and the Migration files disagree.
type DriftKind int

const (
	// ChecksumMismatch is an applied Migration whose file has a different checksum from its
	// ledger entry.
	ChecksumMismatch DriftKind = iota + 1

	// MissingFile is an applied version that no file holds.
	MissingFile

	// OutOfOrder is a pending Migration whose version is below the highest applied one.
	OutOfOrder
)

// String returns the name of the kind.
func (k DriftKind) String() string {
	switch k {
	case ChecksumMismatch:
		return "checksum mismatch"
	case MissingFile:
		return "missing file"
	case OutOfOrder:
		return "out of order"
	default:
		return fmt.Sprintf("DriftKind(%d)", int(k))
	}
}

// A Drift is one disagreement between the Migration ledger and the Migration files.
type Drift struct {
	// Kind is how they disagree.
	Kind DriftKind

	// Version is the version they disagree on.
	Version int64

	// Name is the Migration's name, from its file, or from its ledger entry when the file is
	// missing.
	Name string
}

// DriftError reports every Drift found. While the ledger and the files disagree, no Migration is
// applied.
type DriftError struct {
	// Drifts lists each Drift, ordered by version.
	Drifts []Drift
}

// Error lists each Drift by kind, version and name.
func (e *DriftError) Error() string {
	parts := make([]string, len(e.Drifts))
	for i, d := range e.Drifts {
		parts[i] = fmt.Sprintf("%s at %d_%s", d.Kind, d.Version, d.Name)
	}

	return "migrate: ledger and files disagree: " + strings.Join(parts, "; ")
}

// plan returns the Migrations not in applied, ordered by version. It returns a *DriftError instead
// when an applied Migration's checksum differs from its file's, an applied version has no file,
// or a pending version is below the highest applied one.
func plan(migrations []Migration, applied []Record) ([]Migration, error) {
	files := make(map[int64]Migration, len(migrations))
	for _, m := range migrations {
		files[m.Version] = m
	}

	var drifts []Drift

	done := make(map[int64]bool, len(applied))
	highest := int64(-1)

	for _, r := range applied {
		done[r.Version] = true
		highest = max(highest, r.Version)

		m, ok := files[r.Version]

		switch {
		case !ok:
			drifts = append(drifts, Drift{Kind: MissingFile, Version: r.Version, Name: r.Name})
		case m.Checksum != r.Checksum:
			drifts = append(drifts, Drift{Kind: ChecksumMismatch, Version: m.Version, Name: m.Name})
		}
	}

	var pending []Migration

	for _, m := range migrations {
		if done[m.Version] {
			continue
		}

		if len(applied) > 0 && m.Version < highest {
			drifts = append(drifts, Drift{Kind: OutOfOrder, Version: m.Version, Name: m.Name})
		}

		pending = append(pending, m)
	}

	if len(drifts) > 0 {
		slices.SortFunc(drifts, func(a, b Drift) int { return cmp.Compare(a.Version, b.Version) })

		return nil, &DriftError{Drifts: drifts}
	}

	slices.SortFunc(pending, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })

	return pending, nil
}
