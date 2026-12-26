// The tests in this file rest on POSIX file systems: the permission bits of a
// file or directory, POSIX absolute paths, and ENOTDIR, which Windows reports
// as a missing path, for a path through a regular file.

//go:build !windows

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSystemdInstallWritesTheRenderedUnit(t *testing.T) {
	for _, scope := range []Scope{ScopeSystem, ScopeUser} {
		t.Run(fmt.Sprint(scope), func(t *testing.T) {
			s, _, dir := newTestSystemd(t, scope, 0)
			if err := s.Install(context.Background()); err != nil {
				t.Fatalf("Install: %v", err)
			}
			path := filepath.Join(dir, "demo.service")
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if want := renderUnit(s.cfg, s.hardening, s.notify); !bytes.Equal(got, want) {
				t.Fatalf("unit file =\n%s\nwant\n%s", got, want)
			}
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o644 {
				t.Fatalf("unit file mode = %v, want 0644", fi.Mode().Perm())
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Fatalf("unit directory holds %d entries, want only the unit file", len(entries))
			}
		})
	}
}

// selfUpdatePaths installs s and returns the ReadWritePaths= lines of the unit.
func selfUpdatePaths(t *testing.T, s *systemd, dir string) []string {
	t.Helper()
	if err := s.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	unit, err := os.ReadFile(filepath.Join(dir, "demo.service"))
	if err != nil {
		t.Fatal(err)
	}
	return unitLines(unit, "ReadWritePaths")
}

// newSelfUpdateBinary writes the binary "demo" to a new directory called name
// and returns its path, with no symbolic link in it.
func newSelfUpdateBinary(t *testing.T, name string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, name, "demo")
	if err := os.Mkdir(filepath.Dir(binary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return binary
}

func TestSystemdSelfUpdateKeepsTheBinaryDirectoryWritable(t *testing.T) {
	binary := newSelfUpdateBinary(t, "app")
	dir := filepath.Dir(binary)
	odd := newSelfUpdateBinary(t, `my app%$\"x`)
	link := filepath.Join(t.TempDir(), "demo")
	if err := os.Symlink(binary, link); err != nil {
		t.Fatal(err)
	}
	// line is the ReadWritePaths= line of paths, of which "-" marks one whose absence systemd
	// ignores.
	line := func(paths ...string) []string {
		for i, p := range paths {
			paths[i] = quoteWord(p)
		}
		return []string{"ReadWritePaths=" + strings.Join(paths, " ")}
	}

	tests := []struct {
		name       string
		scope      Scope
		binary     string
		workingDir string
		// h replaces the default hardening of scope when non-nil.
		h    *Hardening
		off  bool
		want []string
	}{
		{name: "default hardening", binary: binary, want: line("-" + dir)},
		{name: "without the option", binary: binary, off: true},
		{name: "custom hardening", binary: binary,
			h: &Hardening{ProtectSystem: "strict", ReadWritePaths: []string{"/data"}}, want: line("/data", "-"+dir)},
		{name: "ProtectHome alone", binary: binary, h: &Hardening{ProtectHome: "read-only"}, want: line("-" + dir)},
		{name: "no protection", binary: binary, h: &Hardening{NoNewPrivileges: true}},
		{name: "directory already listed", binary: binary,
			h: &Hardening{ProtectSystem: "full", ReadWritePaths: []string{dir}}, want: line(dir)},
		{name: "user scope", scope: ScopeUser, binary: binary},
		{name: "protected user scope", scope: ScopeUser, binary: binary,
			h: &Hardening{ProtectHome: "read-only"}, want: line("-" + dir)},
		{name: "another working directory", binary: binary, workingDir: "/srv/demo", want: line("-"+dir, "/srv/demo")},
		{name: "working directory of the binary", binary: binary, workingDir: dir, want: line(dir)},
		{name: "directory that needs quoting", binary: odd, want: line("-" + filepath.Dir(odd))},
		{name: "symbolic link", binary: link, want: line("-" + dir)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _, unitDir := newTestSystemd(t, tt.scope, 0)
			s.cfg.Binary, s.cfg.WorkingDir, s.selfUpdate = tt.binary, tt.workingDir, !tt.off
			if tt.h != nil {
				s.hardening = *tt.h
			}
			if got := selfUpdatePaths(t, s, unitDir); !slices.Equal(got, tt.want) {
				t.Fatalf("ReadWritePaths = %q, want %q", got, tt.want)
			}
		})
	}
}

// An upgrade may lead the link to another directory, which the next Install
// has to read.
func TestSystemdSelfUpdateResolvesTheBinaryAtEachInstall(t *testing.T) {
	first, second := newSelfUpdateBinary(t, "first"), newSelfUpdateBinary(t, "second")
	link := filepath.Join(t.TempDir(), "demo")
	s, _, unitDir := newTestSystemd(t, ScopeSystem, 0)
	s.cfg.Binary, s.selfUpdate = link, true
	s.hardening.ReadWritePaths = make([]string, 0, 1)
	for _, binary := range []string{first, second} {
		_ = os.Remove(link)
		if err := os.Symlink(binary, link); err != nil {
			t.Fatal(err)
		}
		want := []string{"ReadWritePaths=" + quoteWord("-"+filepath.Dir(binary))}
		if got := selfUpdatePaths(t, s, unitDir); !slices.Equal(got, want) {
			t.Fatalf("ReadWritePaths = %q, want %q", got, want)
		}
	}
}

func TestSystemdSelfUpdateRefusesABinaryItCannotResolve(t *testing.T) {
	control := newSelfUpdateBinary(t, "a\nb")
	link := filepath.Join(t.TempDir(), "demo")
	if err := os.Symlink(control, link); err != nil {
		t.Fatal(err)
	}
	for name, binary := range map[string]string{
		"missing":           filepath.Join(t.TempDir(), "missing"),
		"control character": link,
	} {
		t.Run(name, func(t *testing.T) {
			s, run, unitDir := newTestSystemd(t, ScopeSystem, 0)
			s.cfg.Binary, s.cfg.User, s.selfUpdate = binary, "", true
			err := s.Install(context.Background())
			if err == nil || !strings.Contains(err.Error(), "WithSelfUpdate") {
				t.Fatalf("Install = %v, want an error naming WithSelfUpdate", err)
			}
			if name == "missing" && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Install = %v, want one matching fs.ErrNotExist", err)
			}
			if entries, err := os.ReadDir(unitDir); err != nil || len(entries) != 0 {
				t.Errorf("unit directory holds %v, %v, want nothing", entries, err)
			}
			if len(run.calls) != 0 {
				t.Errorf("commands = %q, want none", run.calls)
			}
		})
	}

	s, _, unitDir := newTestSystemd(t, ScopeUser, 0)
	s.cfg.Binary, s.selfUpdate = "/missing/demo", true
	if got := selfUpdatePaths(t, s, unitDir); got != nil {
		t.Errorf("ReadWritePaths = %q without a protection, want none", got)
	}
}

func TestSystemdInstalledUnitPathIsEmptyOnAnError(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, s *systemd)
	}{
		{"unit directory unknown", func(_ *testing.T, s *systemd) {
			s.lookupEnv = func(string) (string, bool) { return "", false }
		}},
		{"unit directory under a regular file", blockUserUnitDir},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := newTestSystemd(t, ScopeUser, 1000)
			tc.setup(t, s)
			path, err := s.installedUnitPath()
			if err == nil || errors.Is(err, ErrNotInstalled) {
				t.Fatalf("installedUnitPath error = %v, want an error other than ErrNotInstalled", err)
			}
			if path != "" {
				t.Fatalf("installedUnitPath = %q, want \"\"", path)
			}
		})
	}
}

func TestSystemdUnreadableUnitDirIsNotNotInstalled(t *testing.T) {
	methods := map[string]func(*systemd, context.Context) error{
		"Uninstall": (*systemd).Uninstall,
		"Start":     (*systemd).Start,
		"Stop":      (*systemd).Stop,
		"Status": func(s *systemd, ctx context.Context) error {
			st, err := s.Status(ctx)
			if st != (Status{State: StateUnknown}) {
				return fmt.Errorf("status = %+v, want only StateUnknown: %w", st, err)
			}
			return err
		},
	}
	for name, method := range methods {
		t.Run(name, func(t *testing.T) {
			s, f, _ := newTestSystemd(t, ScopeUser, 1000)
			blockUserUnitDir(t, s)
			err := method(s, context.Background())
			if err == nil || errors.Is(err, ErrNotInstalled) || !strings.Contains(err.Error(), "stat unit file") {
				t.Fatalf("err = %v, want a stat failure other than ErrNotInstalled", err)
			}
			if len(f.calls) != 0 {
				t.Fatalf("commands = %q, want none", f.calls)
			}
		})
	}
}

func TestCommitUnitFileWritesWithMode0644AndRenames(t *testing.T) {
	dir := t.TempDir()
	f, err := os.CreateTemp(dir, "unit")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "demo.service")
	if err := commitUnitFile(f, []byte("[Unit]\n"), target); err != nil {
		t.Fatalf("commitUnitFile: %v", err)
	}
	if err := f.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("second close err = %v, want os.ErrClosed, the file already closed", err)
	}
	if _, err := os.Stat(f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary file stat err = %v, want it renamed away", err)
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %v, want 0644", fi.Mode().Perm())
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "[Unit]\n" {
		t.Fatalf("unit file = %q, %v, want the data", data, err)
	}
}

func TestSystemdUnitPath(t *testing.T) {
	tests := []struct {
		name  string
		scope Scope
		env   map[string]string
		want  string
		fails bool
	}{
		{"system", ScopeSystem, nil, "/etc/systemd/system/x.service", false},
		{"xdg", ScopeUser, map[string]string{"XDG_CONFIG_HOME": "/c", "HOME": "/h"}, "/c/systemd/user/x.service", false},
		{"home", ScopeUser, map[string]string{"HOME": "/h"}, "/h/.config/systemd/user/x.service", false},
		{"neither", ScopeUser, nil, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &systemd{cfg: Config{Name: "x", Scope: tc.scope}, lookupEnv: env(tc.env)}
			got, err := s.unitPath()
			if tc.fails != (err != nil) || got != tc.want {
				t.Fatalf("unitPath = %q, %v; want %q, fails=%v", got, err, tc.want, tc.fails)
			}
		})
	}
}
