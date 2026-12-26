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
		return 0, err
	}

	return int(info.Sys().(*syscall.Stat_t).Uid), nil
}
