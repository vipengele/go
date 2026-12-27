package update

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"go.vipengele.org/cli/state"
)

// errNotRoots is wrapped by the refusal of [checkStateDirOwner].
var errNotRoots = errors.New("root keeps no state under")

// makeStateDir creates dir, and each missing directory above it, with mode 0700. Every writer of
// the StateDir calls it first: as root it fails, creating nothing, unless [checkStateDirOwner]
// passes.
func makeStateDir(dir string) error {
	return makeStateDirAs(dir, os.Geteuid(), ownerOf)
}

// makeStateDirAs is [makeStateDir] for the effective uid euid. ownerOf returns the uid of the
// directory at a path.
func makeStateDirAs(dir string, euid int, ownerOf func(path string) (int, error)) error {
	if err := checkStateDirOwner(dir, euid, ownerOf); err != nil {
		return err
	}

	return os.MkdirAll(dir, 0o700)
}

// loadStateFile returns the content of the JSON file name in dir, and the zero T when it is missing
// or corrupt. Every reader of the StateDir calls it: as root it opens nothing and returns the zero T
// where [checkStateDirOwner] refuses dir over its owner. A file that cannot be read is an error, and so
// is any other error of that check.
func loadStateFile[T any](dir, name string) (T, error) {
	return loadStateFileAs[T](dir, name, os.Geteuid(), ownerOf)
}

// loadStateFileAs is [loadStateFile] for the effective uid euid. ownerOf returns the uid of the
// directory at a path.
func loadStateFileAs[T any](dir, name string, euid int, ownerOf func(path string) (int, error)) (T, error) {
	var zero T

	if err := checkStateDirOwner(dir, euid, ownerOf); errors.Is(err, errNotRoots) {
		return zero, nil
	} else if err != nil {
		return zero, err
	}

	v, status, err := state.LoadJSON[T](filepath.Join(dir, name))
	if status == state.Unreadable {
		return zero, err
	}

	return v, nil
}

// checkStateDirOwner refuses, for the effective uid 0, a dir where dir itself or a directory above
// it belongs to an account other than root, with an error that wraps [errNotRoots] and names that
// directory: what root creates in a user's home, as under sudo -E, is unreadable to the user, and
// what root reads there is whatever the user wrote. A directory that does not exist is passed over.
// An owner that cannot be read is an error only when no directory above is another account's, so
// that account cannot stop root by breaking the path. Any other euid passes.
//
// A symbolic link in dir is judged by the directory it leads to and by those above the link, not
// by those above its target.
func checkStateDirOwner(dir string, euid int, ownerOf func(path string) (int, error)) error {
	if euid != 0 {
		return nil
	}

	path, err := filepath.Abs(dir)
	if err != nil {
		return err
	}

	var ownerErr error

	for {
		uid, err := ownerOf(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			ownerErr = err
		}

		if err == nil && uid != 0 {
			return fmt.Errorf("%w %s, which belongs to uid %d", errNotRoots, path, uid)
		}

		parent := filepath.Dir(path)
		if parent == path {
			return ownerErr
		}

		path = parent
	}
}
