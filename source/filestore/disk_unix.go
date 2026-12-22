//go:build !windows

package filestore

import (
	"errors"
	"os"
)

// syncDir flushes the entries of root's directory, so a rename in it survives a crash.
func syncDir(root *os.Root) error {
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
