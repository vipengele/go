package filestore

import (
	"context"
	"errors"
)

// ErrNotFound is returned by Read for a name the store does not hold.
var ErrNotFound = errors.New("filestore: file not found")

// ErrNotModified is returned by Read when the file's current version equals the version the
// caller already holds.
var ErrNotModified = errors.New("filestore: file not modified")

// File is the content of a named file at one version. A Store returns a non-empty Version: the
// Cache reads conditionally on it, and an empty one makes every round read the file whole.
type File struct {
	Name    string
	Content []byte
	Version string
}

// Store is the seam through which named files are read.
type Store interface {
	// Read returns the named file. A non-empty ifVersion equal to the file's current version
	// returns ErrNotModified instead of the content; an absent name returns ErrNotFound.
	Read(ctx context.Context, name, ifVersion string) (File, error)
	// List returns the names that begin with prefix, sorted.
	List(ctx context.Context, prefix string) ([]string, error)
}
