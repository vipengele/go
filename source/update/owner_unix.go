//go:build unix

package update

import (
	"io/fs"
	"os"
	"syscall"
)

// ownerOf returns the uid of the account that owns the file at path, following symbolic links.
func ownerOf(path string) (int, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err // [lydite:exclude_from_mutation][the caller reads no uid beside an error]
	}

	uid, _ := idsOf(info)

	return uid, nil
}

// idsOf returns the uid and gid of the file info describes.
func idsOf(info fs.FileInfo) (uid, gid int) {
	st := info.Sys().(*syscall.Stat_t)

	return int(st.Uid), int(st.Gid)
}
