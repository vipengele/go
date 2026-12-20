//go:build !windows

package filestore

import (
	"os"
	"path/filepath"
	"testing"
)

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestSyncDir(t *testing.T) {
	root := openRoot(t, t.TempDir())
	if err := syncDir(root); err != nil {
		t.Fatalf("syncing a directory: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := syncDir(root); err == nil {
		t.Fatal("syncing through a closed root succeeded")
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

// TestDiskOperationsCloseWhatTheyOpen runs each operation many times and fails when the
// descriptors it leaves open grow with the number of calls.
func TestDiskOperationsCloseWhatTheyOpen(t *testing.T) {
	dir := t.TempDir()
	if err := writeDisk(dir, "n", []byte("x"), "v"); err != nil {
		t.Fatal(err)
	}
	root := openRoot(t, dir)
	const calls = 50
	for label, op := range map[string]func(){
		"syncDir":   func() { _ = syncDir(root) },
		"writeDisk": func() { _ = writeDisk(dir, "n", []byte("x"), "v") },
		"readDisk":  func() { readDisk(dir, "n") },
		"removeDisk": func() {
			_ = removeDisk(dir, "gone")
			_ = removeDisk(dir, "n")
		},
		"diskNames": func() { diskNames(dir, "") },
		"failedWrite": func() {
			// A directory squatting on the target makes the rename fail.
			_ = writeDisk(dir, "squat", []byte("x"), "v")
		},
	} {
		if err := os.MkdirAll(filepath.Join(dir, diskFile("squat")), 0o750); err != nil {
			t.Fatal(err)
		}
		before := openFiles(t)
		for range calls {
			op()
		}
		if grown := openFiles(t) - before; grown >= calls {
			t.Fatalf("%s: %d descriptors left open after %d calls", label, grown, calls)
		}
	}
}
