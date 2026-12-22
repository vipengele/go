//go:build windows

package filestore

import "os"

// syncDir does nothing: Windows cannot open a directory for syncing, and NTFS journals the rename.
func syncDir(*os.Root) error { return nil }
