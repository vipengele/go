//go:build !unix

package update

import (
	"io/fs"
	"os"
	"path/filepath"
)

// ownerOf is never called: only the effective uid 0 asks for an owner, and no process has it here.
func ownerOf(string) (int, error) {
	return 0, nil
}

// ownerIDs gives every file one owner, so none here ever needs another.
func ownerIDs(fs.FileInfo) (uid, gid int) {
	return 0, 0
}

// openStaged opens the file at name for reading.
func openStaged(name string) (*os.File, error) {
	return os.Open(filepath.Clean(name))
}

// chmodStaged sets the mode of the file f by its name: Windows changes none through a handle opened
// for reading.
func chmodStaged(f *os.File, mode os.FileMode) error {
	return os.Chmod(f.Name(), mode)
}
