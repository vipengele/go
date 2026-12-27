package config

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.vipengele.org/cli/spec"
)

// foreign is the uid of the account that is not the one running "config edit".
const foreign = 4321

// TestEditAsRootRefusesADirectoryOfAnotherAccount gives directories to another account by the lookup
// of owners alone, so that it runs as any account.
func TestEditAsRootRefusesADirectoryOfAnotherAccount(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process has the effective uid 0 on Windows")
	}
	const original, edited = "Name: a\n", "Name: b\n"
	tests := []struct {
		name string
		// foreign is the directory of the other account, relative to the test's.
		foreign string
		// links are the links to make, each a path and what it leads to. The configuration file is
		// home/tool/config.yaml, and a regular file unless a link takes its place.
		links [][2]string
		// file is the configuration file the edit changes, relative to the test's directory.
		file    string
		missing bool
		allowed bool
	}{
		{name: "none", file: "home/tool/config.yaml", allowed: true},
		{name: "its own", foreign: "home/tool", file: "home/tool/config.yaml"},
		{name: "higher up", foreign: "home", file: "home/tool/config.yaml"},
		{name: "above a missing directory", foreign: "home", file: "home/tool/config.yaml", missing: true},
		{name: "none above a missing directory", file: "home/tool/config.yaml", missing: true, allowed: true},
		{
			name: "of the file a link leads to", foreign: "other", file: "other/dot.yaml",
			links: [][2]string{{"home/tool/config.yaml", "../../other/dot.yaml"}},
		},
		{
			name: "of a link on the way", foreign: "other", file: "own/dot.yaml",
			links: [][2]string{{"home/tool/config.yaml", "../../other/link"}, {"other/link", "../own/dot.yaml"}},
		},
		{
			name: "a linked directory leads into", foreign: "other", file: "other/sub/config.yaml",
			links: [][2]string{{"home/tool", "../other/sub"}},
		},
		{
			name: "a linked directory leads into, without a file", foreign: "other", file: "other/sub/config.yaml",
			links: [][2]string{{"home/tool", "../other/sub"}}, missing: true,
		},
		{
			name: "none behind a link", file: "own/dot.yaml", allowed: true,
			links: [][2]string{{"home/tool/config.yaml", "../../own/dot.yaml"}},
		},
	}
	for _, tt := range tests {
		for _, euid := range []int{0, foreign + 1} {
			name := tt.name + " as root"
			if euid != 0 {
				name = tt.name + " as another account"
			}
			t.Run(name, func(t *testing.T) {
				dir, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				in := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
				for _, d := range []string{"home", "own", "other/sub"} {
					if err := os.MkdirAll(in(d), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				for _, l := range tt.links {
					if err := errors.Join(os.MkdirAll(filepath.Dir(in(l[0])), 0o700), os.Symlink(l[1], in(l[0]))); err != nil {
						t.Fatal(err)
					}
				}
				if !tt.missing {
					if err := errors.Join(os.MkdirAll(filepath.Dir(in(tt.file)), 0o700), os.WriteFile(in(tt.file), []byte(original), 0o600)); err != nil {
						t.Fatal(err)
					}
				}
				var theirs fs.FileInfo
				if tt.foreign != "" {
					if theirs, err = os.Stat(in(tt.foreign)); err != nil {
						t.Fatal(err)
					}
				}
				who := account{euid: euid, ownerOf: func(info fs.FileInfo) int {
					if theirs != nil && os.SameFile(info, theirs) {
						return foreign
					}
					return 0
				}}
				opened := false
				editor := func(_ context.Context, _ *spec.Env, path string) error {
					opened = true
					return os.WriteFile(path, []byte(edited), 0o600)
				}
				inv := spec.NewInvocation((&spec.Env{}).Resolved(), nil, nil)
				err = edit(t.Context(), inv, Options[struct{ Name string }]{Path: in("home/tool/config.yaml")}, editor, who)

				if tt.allowed || euid != 0 {
					if got, readErr := os.ReadFile(in(tt.file)); err != nil || readErr != nil || string(got) != edited {
						t.Errorf("edit = %v, file holds %q, %v; want the edit written", err, got, readErr)
					}
					return
				}
				want := in(tt.foreign) + " belongs to uid 4321 and not to root"
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("edit = %v, want an error with %q", err, want)
				}
				if opened {
					t.Error("the editor ran, want it not to")
				}
				if _, statErr := os.Stat(in("home/tool")); tt.missing && len(tt.links) == 0 && !errors.Is(statErr, fs.ErrNotExist) {
					t.Errorf("Stat of the missing directory = %v, want it not made", statErr)
				}
				if got, _ := os.ReadFile(in(tt.file)); !tt.missing && string(got) != original {
					t.Errorf("file holds %q, want it unchanged", got)
				}
			})
		}
	}
}

func TestCheckPathRefusesWhatItCannotFollow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process has the effective uid 0 on Windows")
	}
	root := account{ownerOf: func(fs.FileInfo) int { return 0 }}
	t.Run("a path below a file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := root.checkPath(filepath.Join(file, "config.yaml")); err == nil {
			t.Error("checkPath = nil, want an error")
		}
	})
	t.Run("a relative path in a working directory that is gone", func(t *testing.T) {
		gone := filepath.Join(t.TempDir(), "gone")
		if err := os.Mkdir(gone, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Chdir(gone)
		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}
		if err := root.checkPath("config.yaml"); err == nil {
			t.Error("checkPath = nil, want an error")
		}
	})
}

// TestCurrentAccountFindsTheOwnerOfAFile makes a file, which belongs to the account that runs the test.
func TestCurrentAccountFindsTheOwnerOfAFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process has a uid on Windows")
	}
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	who := currentAccount()
	if got := who.ownerOf(info); who.euid != os.Geteuid() || got != who.euid {
		t.Errorf("account has euid %d and finds owner %d, want %d for both", who.euid, got, os.Geteuid())
	}
}
