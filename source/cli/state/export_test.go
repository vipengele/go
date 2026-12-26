package state

import "os"

// Steps exposes the write path to the external tests, so a test can replace one step.
type Steps = steps

// NewSteps exposes newSteps to the external tests.
func NewSteps() Steps { return newSteps() }

// WriteFileWith runs WriteFile through s.
func WriteFileWith(s Steps, path string, data []byte, mode os.FileMode) error {
	return s.writeFile(path, data, mode)
}

// SyncDir exposes syncDir to the external tests.
func SyncDir(dir string) error { return syncDir(dir) }

// SyncDirFor exposes syncDirFor to the external tests.
func SyncDirFor(goos string) func(dir string) error { return syncDirFor(goos) }

// SyncOpened exposes syncOpened to the external tests.
func SyncOpened(dir string, open func() (*os.File, error)) error { return syncOpened(dir, open) }
