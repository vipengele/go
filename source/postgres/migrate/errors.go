package migrate

import "fmt"

// A MigrationError is a Migration that failed to apply, which stops the run. A Migration run in a
// transaction is rolled back with its ledger entry. A Migration marked no-transaction keeps
// whatever it changed before failing and is not recorded, or, when only its ledger entry failed,
// keeps all of it unrecorded. A caller matches it with errors.As.
type MigrationError struct {
	// Version is the failed Migration's version.
	Version int64

	// Name is the failed Migration's name.
	Name string

	// Err is why it failed, such as the server's *pgconn.PgError.
	Err error
}

// Error names the Migration and why it failed.
func (e *MigrationError) Error() string {
	return fmt.Sprintf("migrate: apply %d_%s: %v", e.Version, e.Name, e.Err)
}

// Unwrap returns Err.
func (e *MigrationError) Unwrap() error {
	return e.Err
}
