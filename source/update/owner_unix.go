//go:build unix

package update

import (
	"os"
	"syscall"
)

// ownerOf returns the uid of the account that owns the file at path, following symbolic links.
func ownerOf(path string) (int, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err // [lydite:exclude_from_mutation][the caller reads no uid beside an error]
	}

	return int(info.Sys().(*syscall.Stat_t).Uid), nil
}
