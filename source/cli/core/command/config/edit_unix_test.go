//go:build unix

package config_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestEditRefusesALinkToAFIFO(t *testing.T) {
	opts := options(t, "")
	opts.Editor = neverCalled(t)
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("cannot make a FIFO: %v", err)
	}
	if err := os.Symlink(fifo, opts.Path); err != nil {
		t.Fatal(err)
	}
	r := runEdit(t, opts, terminalEnv(""))
	if r.err == nil || !strings.Contains(r.err.Error(), "is not a regular file") {
		t.Errorf("Run = %v, want the refusal of what is not a regular file", r.err)
	}
}

func TestEditByRootGivesTheFileToTheOwnerOfItsDirectory(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const owner = 65534
	opts, _ := editWith(t, "name: tool\n", validEdit)
	if err := os.Chown(filepath.Dir(opts.Path), owner, owner); err != nil {
		t.Skipf("cannot change the owner: %v", err)
	}
	if r := runEdit(t, opts, terminalEnv("")); r.err != nil {
		t.Fatalf("Run: %v", r.err)
	}
	assertFile(t, opts.Path, validEdit)
	info, err := os.Stat(opts.Path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Sys().(*syscall.Stat_t); got.Uid != owner || got.Gid != owner {
		t.Errorf("file belongs to %d:%d, want %d:%d", got.Uid, got.Gid, owner, owner)
	}
}

func TestEditFailsWhenTheFileMayNotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may read every file")
	}
	opts := options(t, "name: tool\n")
	opts.Editor = neverCalled(t)
	if err := os.Chmod(opts.Path, 0); err != nil {
		t.Fatal(err)
	}
	if r := runEdit(t, opts, terminalEnv("")); !errors.Is(r.err, fs.ErrPermission) {
		t.Errorf("Run = %v, want an error matching fs.ErrPermission", r.err)
	}
}
