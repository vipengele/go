package migrate

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"testing"
	"testing/fstest"

	"go.vipengele.org/postgres"
)

// The lock key is shared by every runner of a schema, whatever version of this package it runs,
// so its value is fixed: a different key lets two runs migrate the same ledger at once.
func TestLockKeyIsFixedPerSchema(t *testing.T) {
	t.Parallel()

	for schema, want := range map[string]int64{
		DefaultSchema: -4659398994553192374,
		"app":         6768557626731189442,
	} {
		if got := lockKey(schema); got != want {
			t.Errorf("lockKey(%q) = %d, want %d", schema, got, want)
		}
	}
}

// A Runner logs to cfg.Logger, and to a discarding logger when it is nil, so a run that logs never
// dereferences a nil logger.
func TestNewUsesTheConfiguredLoggerOrDiscards(t *testing.T) {
	t.Parallel()

	cfg := postgres.Config{Direct: "postgres://u@db.invalid/db"}

	r, err := New(cfg, fstest.MapFS{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if r.logger == nil {
		t.Fatal("New with no Logger: the runner's logger is nil")
	}

	if r.logger.Handler() != slog.DiscardHandler {
		t.Errorf("New with no Logger: handler = %T, want slog.DiscardHandler", r.logger.Handler())
	}

	cfg.Logger = slog.New(slog.NewTextHandler(t.Output(), nil))

	if r, err = New(cfg, fstest.MapFS{}); err != nil {
		t.Fatalf("New: %v", err)
	}

	if r.logger != cfg.Logger {
		t.Errorf("New with a Logger: the runner logs elsewhere")
	}
}

func TestKindsAndStatesHaveNames(t *testing.T) {
	t.Parallel()

	for v, want := range map[fmt.Stringer]string{
		ChecksumMismatch: "checksum mismatch",
		MissingFile:      "missing file",
		OutOfOrder:       "out of order",
		DriftKind(9):     "DriftKind(9)",
		Pending:          "pending",
		Applied:          "applied",
		Drifted:          "drifted",
		State(9):         "State(9)",
	} {
		if got := v.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}

var errUnreadable = errors.New("unreadable")

// unreadableDir is a file system whose root cannot be listed.
type unreadableDir struct{}

func (unreadableDir) Open(string) (fs.File, error) { return nil, errUnreadable }

// unreadableFiles is a file system whose root lists its files and whose files cannot be read.
type unreadableFiles struct{ fstest.MapFS }

func (unreadableFiles) Open(string) (fs.File, error) { return nil, errUnreadable }

func (unreadableFiles) ReadFile(string) ([]byte, error) { return nil, errUnreadable }

// load returns why the root or a Migration file could not be read.
func TestLoadFailsOnAnUnreadableFileSystem(t *testing.T) {
	t.Parallel()

	for _, fsys := range []fs.FS{unreadableDir{}, unreadableFiles{fstest.MapFS{"1_a.sql": &fstest.MapFile{}}}} {
		if _, err := load(fsys); !errors.Is(err, errUnreadable) {
			t.Errorf("load(%T) error = %v, want %v", fsys, err, errUnreadable)
		}
	}
}

// status reports a ledger holding more versions than there are files, each without a file drifted.
func TestStatusOfMoreAppliedThanFiles(t *testing.T) {
	t.Parallel()

	applied := []Record{{Version: 1, Name: "a", Checksum: "ca"}, {Version: 2, Name: "b", Checksum: "cb"}}
	want := []MigrationStatus{
		{Version: 1, Name: "a", State: Applied},
		{Version: 2, Name: "b", State: Drifted, Drift: MissingFile},
	}

	got := status([]Migration{migration(1, "a", "ca")}, applied)
	if !slices.Equal(got, want) {
		t.Fatalf("status = %+v, want %+v", got, want)
	}
}
