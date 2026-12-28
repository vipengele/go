//go:build unix

package update

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// ownerOf returns the uid of the account that owns the file at path, following symbolic links.
func ownerOf(path string) (int, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err // [lydite:exclude_from_mutation][the caller reads no uid beside an error]
	}

	uid, _ := ownerIDs(info)

	return uid, nil
}

// ownerIDs returns the uid and gid of the file info describes.
func ownerIDs(info fs.FileInfo) (uid, gid int) {
	st := info.Sys().(*syscall.Stat_t)

	return int(st.Uid), int(st.Gid)
}

// openStaged opens the file at name, and not one a symbolic link there leads to. It never waits, as
// opening a named pipe would.
func openStaged(name string) (*os.File, error) {
	return os.OpenFile(filepath.Clean(name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// chmodStaged sets the mode of f, whatever its name leads to by now.
func chmodStaged(f *os.File, mode os.FileMode) error {
	return f.Chmod(mode)
}
