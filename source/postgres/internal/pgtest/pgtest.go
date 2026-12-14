// Package pgtest gives the tests that need a database its two endpoints, read from the
// environment. testdata/compose.yaml starts a database that serves both.
package pgtest

import (
	"os"
	"testing"
)

const (
	// DirectEnv names the variable holding the URL of the direct endpoint: Postgres itself.
	DirectEnv = "POSTGRES_TEST_DIRECT_URL"

	// PooledEnv names the variable holding the URL of the pooled endpoint: PgBouncer in
	// transaction mode with max_prepared_statements = 0, in front of the same database.
	PooledEnv = "POSTGRES_TEST_POOLED_URL"
)

// URLs returns the direct and the pooled URL, and skips t when either variable is unset or empty.
// A skipped test exits 0, so whatever runs these tests to gate a change checks that none skipped.
func URLs(t testing.TB) (direct, pooled string) {
	t.Helper()

	direct, pooled = os.Getenv(DirectEnv), os.Getenv(PooledEnv)
	if direct == "" || pooled == "" {
		t.Skipf("%s and %s are not both set; see testdata/compose.yaml", DirectEnv, PooledEnv)
	}

	return direct, pooled
}
