//go:build windows

package filestore

// syncDir does nothing: Windows cannot open a directory for syncing, and NTFS journals the rename.
func syncDir(string) error { return nil }
