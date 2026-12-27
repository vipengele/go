//go:build !unix

package config

import "io/fs"

// ownerOf is never called: only the effective uid 0 asks for an owner, and no process has it here.
func ownerOf(fs.FileInfo) int {
	return -1
}
