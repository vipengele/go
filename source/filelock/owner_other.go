//go:build !unix

package filelock

import "io/fs"

// ownerOf is never called: only the effective uid 0 asks for an owner, and no process has it here.
func ownerOf(fs.FileInfo) (uid, gid int) {
	return -1, -1
}
