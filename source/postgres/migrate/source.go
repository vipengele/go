// Package migrate applies a database's Migrations forward and records each in its Migration ledger.
package migrate

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
)

// noTransactionMarker, as the first line of a file, makes its Migration run outside a transaction.
const noTransactionMarker = "-- migrate:no-transaction"

// A Migration is one forward change to a database's schema, read from a file <version>_<name>.sql.
type Migration struct {
	// Version orders the Migration; the file's zero padding is not part of it.
	Version int64

	// Name is the part of the file name between the version's underscore and ".sql".
	Name string

	// SQL is the file's content with every "\r\n" replaced by "\n". It is what runs and what
	// Checksum is taken over, so the same file checked out with either line ending matches.
	SQL string

	// Checksum is the hex-encoded SHA-256 of SQL.
	Checksum string

	// NoTransaction is set when the first line of the file is "-- migrate:no-transaction": the
	// Migration runs outside a transaction and is recorded after it succeeds.
	NoTransaction bool
}

// load reads the Migrations at the root of fsys, ordered by version. A file ending in ".sql" whose
// name is not <version>_<name>.sql, or a version held by two files, is an error naming the file.
// Other files and subdirectories are ignored, and a root holding no Migration yields none.
func load(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("migrate: read migrations: %w", err)
	}

	var migrations []Migration

	seen := make(map[int64]string)

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}

		m, err := parse(fsys, entry.Name())
		if err != nil {
			return nil, err
		}

		if other, ok := seen[m.Version]; ok {
			return nil, fmt.Errorf("migrate: %s and %s share version %d", other, entry.Name(), m.Version)
		}

		seen[m.Version] = entry.Name()
		migrations = append(migrations, m)
	}

	slices.SortFunc(migrations, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })

	return migrations, nil
}

// parse reads the Migration in the file named file at the root of fsys.
func parse(fsys fs.FS, file string) (Migration, error) {
	stem := strings.TrimSuffix(file, ".sql")
	digits, name, ok := strings.Cut(stem, "_")

	if !ok || name == "" || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return Migration{}, fmt.Errorf("migrate: %s is not named <version>_<name>.sql", file)
	}

	version, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return Migration{}, fmt.Errorf("migrate: %s: version %s is not a 64-bit integer", file, digits)
	}

	content, err := fs.ReadFile(fsys, file)
	if err != nil {
		return Migration{}, fmt.Errorf("migrate: read %s: %w", file, err)
	}

	sql := strings.ReplaceAll(string(content), "\r\n", "\n")
	sum := sha256.Sum256([]byte(sql))
	firstLine, _, _ := strings.Cut(sql, "\n")

	return Migration{
		Version:       version,
		Name:          name,
		SQL:           sql,
		Checksum:      hex.EncodeToString(sum[:]),
		NoTransaction: strings.TrimSpace(firstLine) == noTransactionMarker,
	}, nil
}
