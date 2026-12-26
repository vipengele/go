package update

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// makeStateDir creates dir, and each missing directory above it, with mode 0700. Every writer of
// the StateDir calls it first: as root it fails, creating nothing, unless [checkStateDirOwner]
// passes.
func makeStateDir(dir string) error {
	return makeStateDirAs(dir, os.Geteuid(), ownerOf)
}

// makeStateDirAs is [makeStateDir] for the effective uid euid. ownerOf returns the uid of the
// directory at a path.
func makeStateDirAs(dir string, euid int, ownerOf func(path string) (int, error)) error {
	if euid == 0 {
		if err := checkStateDirOwner(dir, ownerOf); err != nil {
			return err
		}
	}

	return os.MkdirAll(dir, 0o700)
}

// checkStateDirOwner refuses a dir where dir itself or a directory above it belongs to an account
// other than root, naming that directory: what root creates in a user's home, as under sudo -E, is
// unreadable to the user. A directory that does not exist is passed over.
//
// A symbolic link in dir is judged by the directory it leads to and by those above the link, not
// by those above its target.
func checkStateDirOwner(dir string, ownerOf func(path string) (int, error)) error {
	path, err := filepath.Abs(dir)
	if err != nil {
		return err
	}

	for {
		uid, err := ownerOf(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}

		if err == nil && uid != 0 {
			return fmt.Errorf("root keeps no state under %s, which belongs to uid %d", path, uid)
		}

		parent := filepath.Dir(path)
		if parent == path {
			return nil
		}

		path = parent
	}
}
