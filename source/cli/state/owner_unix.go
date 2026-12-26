//go:build unix

package state

import (
	"io/fs"
	"syscall"
)

// ownerOf returns the uid and gid of the file info describes.
func ownerOf(info fs.FileInfo) (uid, gid int) {
	st := info.Sys().(*syscall.Stat_t)

	return int(st.Uid), int(st.Gid)
}
