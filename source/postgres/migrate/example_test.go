package migrate_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing/fstest"
	"time"

	"go.vipengele.org/postgres"
	"go.vipengele.org/postgres/migrate"
)

func ExampleNew() {
	files := fstest.MapFS{
		"0001_create_users.sql": {Data: []byte("CREATE TABLE users (id bigint PRIMARY KEY);")},
		"0002_add_email.sql":    {Data: []byte("ALTER TABLE users ADD COLUMN email text;")},
		"README.md":             {Data: []byte("ignored")},
	}
	cfg := postgres.Config{Direct: "postgres://app@db.invalid:5432/app?sslmode=verify-full"}

	// New dials nothing; Migrate and Status do.
	runner, err := migrate.New(cfg, files, migrate.WithSchema("app_migrations"))
	fmt.Println(runner != nil, err)
	// Output: true <nil>
}

func ExampleNew_subdirectory() {
	// An embed.FS declared with //go:embed migrations/*.sql holds the directory migrations at its
	// root; fs.Sub makes the directory the root.
	embedded := fstest.MapFS{
		"migrations/0001_create_users.sql": {Data: []byte("CREATE TABLE users (id bigint PRIMARY KEY);")},
	}
	files, err := fs.Sub(embedded, "migrations")
	if err != nil {
		fmt.Println(err)
		return
	}
	cfg := postgres.Config{Direct: "postgres://app@db.invalid:5432/app?sslmode=verify-full"}

	runner, err := migrate.New(cfg, files)
	fmt.Println(runner != nil, err)
	// Output: true <nil>
}

func ExampleNew_pooledOnly() {
	cfg := postgres.Config{Pooled: "postgres://app@pooler.invalid:6432/app?sslmode=verify-full"}

	_, err := migrate.New(cfg, fstest.MapFS{})

	var cerr *postgres.ConfigError
	if errors.As(err, &cerr) {
		fmt.Println(cerr.Role, cerr.Field)
	}
	// Output: direct Direct
}

func ExampleRunner_Migrate() {
	var runner *migrate.Runner // from migrate.New

	// The deadline bounds the wait for the migration lock and the work on the database; reading
	// the Migrations from the fs.FS does not observe it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	applied, err := runner.Migrate(ctx)

	var drift *migrate.DriftError
	var failed *migrate.MigrationError

	switch {
	case errors.As(err, &drift):
		for _, d := range drift.Drifts {
			fmt.Println(d.Kind, d.Version, d.Name)
		}
	case errors.As(err, &failed):
		fmt.Println("failed at", failed.Version, failed.Err)
	case err != nil:
		fmt.Println(err)
	}

	fmt.Println(len(applied), "applied")
}

func ExampleRunner_Status() {
	var runner *migrate.Runner // from migrate.New

	statuses, err := runner.Status(context.Background())
	if err != nil {
		fmt.Println(err)

		return
	}

	for _, s := range statuses {
		fmt.Println(s.Version, s.Name, s.State)
	}
}

func ExampleDriftError() {
	err := error(&migrate.DriftError{Drifts: []migrate.Drift{
		{Kind: migrate.ChecksumMismatch, Version: 1, Name: "create_users"},
	}})

	var drift *migrate.DriftError
	if errors.As(err, &drift) {
		fmt.Println(drift.Drifts[0].Kind)
	}
	// Output: checksum mismatch
}
