package migrate

import (
	"context"
	"time"
)

// A Record is the Migration ledger's entry for one applied Migration.
type Record struct {
	// Version is the applied Migration's version.
	Version int64

	// Name is the applied Migration's name.
	Name string

	// Checksum is the hex-encoded SHA-256 of the Migration's SQL when it was applied.
	Checksum string

	// AppliedAt is when the Migration was applied.
	AppliedAt time.Time
}

// A ledger is the Migration ledger of one database.
type ledger interface {
	// applied returns the entry of every applied Migration, in any order.
	applied(ctx context.Context) ([]Record, error)

	// record adds the entry of m, stamped with the time it is recorded.
	record(ctx context.Context, m Migration) error
}
