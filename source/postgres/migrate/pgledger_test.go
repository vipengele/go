package migrate

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

var errQuery = errors.New("query failed")

// failingRow is a row whose Scan fails after setting every bool destination to true, so a caller
// that reads a destination after a failed Scan reads true.
type failingRow struct{}

func (failingRow) Scan(dest ...any) error {
	for _, d := range dest {
		if b, ok := d.(*bool); ok {
			*b = true
		}
	}

	return errQuery
}

// failingQuerier is a querier whose every row fails to scan.
type failingQuerier struct{ querier }

func (failingQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return failingRow{} }

// exists reports no ledger alongside the error when the lookup fails.
func TestLedgerExistsReportsNothingWhenTheLookupFails(t *testing.T) {
	t.Parallel()

	found, err := pgLedger{q: failingQuerier{}, schema: DefaultSchema}.exists(t.Context())
	if !errors.Is(err, errQuery) || found {
		t.Fatalf("exists() = %v, %v, want false and %v", found, err, errQuery)
	}
}
