//go:build unix

package config

import (
	"io/fs"
	"syscall"
)

// ownerOf returns the uid of the file info describes.
func ownerOf(info fs.FileInfo) int {
	return int(info.Sys().(*syscall.Stat_t).Uid)
}
