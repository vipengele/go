//go:build !windows

package filestore

import (
	"os"
	"testing"
)

func TestSyncDir(t *testing.T) {
	if err := syncDir(t.TempDir()); err != nil {
		t.Fatalf("syncing a directory: %v", err)
	}
	if err := syncDir(t.TempDir() + "/absent"); err == nil {
		t.Fatal("syncing a missing directory succeeded")
	}
	// A character device does not support fsync.
	if err := syncDir(os.DevNull); err == nil {
		t.Fatal("syncing the null device succeeded")
	}
}

// openFiles counts the file descriptors the process holds.
func openFiles(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestSyncDirClosesTheDirectory(t *testing.T) {
	dir := t.TempDir()
	const calls = 50
	before := openFiles(t)
	for range calls {
		if err := syncDir(dir); err != nil {
			t.Fatal(err)
		}
	}
	if grown := openFiles(t) - before; grown >= calls {
		t.Fatalf("%d descriptors left open after %d syncs", grown, calls)
	}
}
