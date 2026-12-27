//go:build !unix

package update

import "io/fs"

// ownerOf is never called: only the effective uid 0 asks for an owner, and no process has it here.
func ownerOf(string) (int, error) {
	return 0, nil
}

// idsOf gives every file one owner, so none here ever needs another.
func idsOf(fs.FileInfo) (uid, gid int) {
	return 0, 0
}
