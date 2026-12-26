//go:build unix

package state_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"go.vipengele.org/cli/state"
)

// Owners the tests give to a directory, a file and a symbolic link. No test needs the accounts to
// exist.
const (
	dirID  = 65531
	fileID = 65532
	linkID = 65533
)

// owner is the uid and gid of a file.
type owner struct{ uid, gid int }

func ownerOf(t *testing.T, path string) owner {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	st := info.Sys().(*syscall.Stat_t)

	return owner{int(st.Uid), int(st.Gid)}
}

func needsRoot(t *testing.T) {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("needs root, to give files to other accounts")
	}
}

// asRoot returns the write path of WithInheritedOwner run by root, whoever runs the test: a
// directory reads as owned by dirID, a link by linkID and a file by the account file, and the owner
// the new file is given goes to given instead of to the file.
func asRoot(file int, given *[]owner) state.Steps {
	s := state.NewSteps()
	s.InheritOwner = true
	s.Geteuid = func() int { return 0 }
	s.OwnerOf = func(info fs.FileInfo) (int, int) {
		switch info.Mode().Type() {
		case fs.ModeDir:
			return dirID, dirID
		case fs.ModeSymlink:
			return linkID, linkID
		default:
			return file, file
		}
	}
	s.Chown = func(_ *os.File, uid, gid int) error {
		*given = append(*given, owner{uid, gid})

		return nil
	}

	return s
}

func TestInheritedOwnerRule(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		setUp func(t *testing.T, path string)
		file  int
		want  int
	}{
		{name: "no file: the directory's", setUp: func(*testing.T, string) {}, want: dirID},
		{
			name:  "a file of an account: that account's",
			setUp: func(t *testing.T, path string) { t.Helper(); writeAt(t, path, "old", 0o600) },
			file:  fileID,
			want:  fileID,
		},
		{
			name:  "a file of root's: the directory's",
			setUp: func(t *testing.T, path string) { t.Helper(); writeAt(t, path, "old", 0o600) },
			file:  0,
			want:  dirID,
		},
		{
			name: "a link: the link's, not its target's",
			setUp: func(t *testing.T, path string) {
				t.Helper()

				target := filepath.Join(t.TempDir(), "target")
				writeAt(t, target, "target", 0o600)

				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			},
			file: fileID,
			want: linkID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "up.json")
			tt.setUp(t, path)

			var given []owner
			if err := state.WriteFileWith(asRoot(tt.file, &given), path, []byte("new"), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			if len(given) != 1 || given[0] != (owner{tt.want, tt.want}) {
				t.Errorf("owner given = %v, want %d once", given, tt.want)
			}

			assertFile(t, path, "new", 0o600)
			assertEntries(t, dir, "up.json")
		})
	}
}

// TestRealOwnerCallsGiveTheDirectorysOwner replaces the effective uid alone. The directory is the
// test's own, so any account may make the change of owner. Root, whose own files need none, gives the
// directory to another account first.
func TestRealOwnerCallsGiveTheDirectorysOwner(t *testing.T) {
	t.Parallel()

	s := state.NewSteps()
	state.WithInheritedOwner()(&s)
	s.Geteuid = func() int { return 0 }

	var given []owner

	chown := s.Chown
	s.Chown = func(f *os.File, uid, gid int) error {
		given = append(given, owner{uid, gid})

		return chown(f, uid, gid)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "up.json")
	uid := os.Getuid()

	if uid == 0 {
		uid = dirID
		if err := os.Chown(dir, uid, dirID); err != nil {
			t.Fatal(err)
		}
	}

	if err := state.WriteFileWith(s, path, []byte("new"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	want := ownerOf(t, dir)
	if len(given) != 1 || given[0] != want || want.uid != uid {
		t.Errorf("owner given = %v, want %v once, the owner of the directory", given, want)
	}

	if got := ownerOf(t, path); got != want {
		t.Errorf("owner of the file = %v, want %v", got, want)
	}
}

// TestDirectoryOfRootsNeedsNoChangeOfOwner writes where changing an owner is refused, as it is for a
// root without CAP_CHOWN.
func TestDirectoryOfRootsNeedsNoChangeOfOwner(t *testing.T) {
	t.Parallel()

	s := state.NewSteps()
	s.InheritOwner = true
	s.Geteuid = func() int { return 0 }
	s.OwnerOf = func(fs.FileInfo) (int, int) { return 0, 1000 }
	s.Chown = func(*os.File, int, int) error { return syscall.EPERM }

	path := filepath.Join(t.TempDir(), "up.json")

	if err := state.WriteFileWith(s, path, []byte("new"), 0o600); err != nil {
		t.Errorf("WriteFile: %v", err)
	}
}

func TestOwnerIsLeftAlone(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(s *state.Steps)
	}{
		{name: "without the option", change: func(s *state.Steps) { s.InheritOwner = false }},
		{name: "not root", change: func(s *state.Steps) { s.Geteuid = func() int { return fileID } }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var given []owner

			s := asRoot(fileID, &given)
			tt.change(&s)

			path := filepath.Join(t.TempDir(), "up.json")
			if err := state.WriteFileWith(s, path, []byte("new"), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			if len(given) != 0 {
				t.Errorf("owner given = %v, want none", given)
			}
		})
	}
}

// TestOptionWritesForAnyAccount gives the option as a caller does.
func TestOptionWritesForAnyAccount(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "up.json")

	if err := state.WriteFile(path, []byte("new"), 0o600, state.WithInheritedOwner()); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	assertFile(t, path, "new", 0o600)
}

func TestFailedStepOfRootKeepsTheOldFile(t *testing.T) {
	t.Parallel()

	errStep := errors.New("step failed")

	tests := map[string]func(s *state.Steps){
		"write": func(s *state.Steps) { s.Write = func(*os.File, []byte) (int, error) { return 0, errStep } },
		"chown": func(s *state.Steps) { s.Chown = func(*os.File, int, int) error { return errStep } },
		"chmod": func(s *state.Steps) { s.Chmod = func(*os.File, os.FileMode) error { return errStep } },
		"sync":  func(s *state.Steps) { s.Sync = func(*os.File) error { return errStep } },
		"close": func(s *state.Steps) {
			s.CloseWritten = func(f *os.File) error { return errors.Join(f.Close(), errStep) }
		},
	}

	for name, fail := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "up.json")
			writeAt(t, path, "old", 0o600)

			var given []owner

			s := asRoot(fileID, &given)
			fail(&s)

			if err := state.WriteFileWith(s, path, []byte("new"), 0o600); !errors.Is(err, errStep) {
				t.Fatalf("WriteFile = %v, want an error matching %v", err, errStep)
			}

			assertFile(t, path, "old", 0o600)
			assertEntries(t, dir, "up.json")
		})
	}
}

// TestRootReportsWhatTheFileSystemRefuses covers the operations that have no step to replace.
func TestRootReportsWhatTheFileSystemRefuses(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, path, want string }{
		{name: "no directory", path: "missing/up.json", want: "state: open directory of "},
		{name: "a name too long to look up", path: strings.Repeat("a", 300), want: "state: read owner for "},
		{name: "a name too long for a temporary file", path: strings.Repeat("a", 240), want: "state: create temp for "},
		{name: "a directory in the file's place", path: "taken", want: "state: replace "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "taken"), 0o700); err != nil {
				t.Fatal(err)
			}

			var given []owner

			err := state.WriteFileWith(asRoot(fileID, &given), filepath.Join(dir, tt.path), []byte("new"), 0o600)
			if err == nil || !strings.HasPrefix(err.Error(), tt.want) {
				t.Errorf("WriteFile = %v, want an error starting %q", err, tt.want)
			}

			assertEntries(t, dir, "taken")
		})
	}
}

func TestDirectorySyncReportsItsFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	if err := state.SyncOpened(dir, func() (*os.File, error) { return d, nil }); !errors.Is(err, os.ErrClosed) {
		t.Errorf("sync of a closed directory = %v, want %v", err, os.ErrClosed)
	}
}

// TestSwappedTemporaryFileIsNotFollowed puts a link to another file at the temporary path before the
// owner and the mode change, as the account the directory belongs to can.
func TestSwappedTemporaryFileIsNotFollowed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	created := filepath.Join(dir, "created")
	victim := filepath.Join(t.TempDir(), "victim")
	writeAt(t, victim, "victim", 0o644)

	before := ownerOf(t, victim)

	var given []owner

	s := asRoot(fileID, &given)
	s.Write = func(f *os.File, data []byte) (int, error) {
		n, err := f.Write(data)

		return n, errors.Join(err, os.Rename(f.Name(), created), os.Symlink(victim, f.Name()))
	}
	s.Chown = func(f *os.File, uid, gid int) error {
		got, err := f.Stat()
		if err != nil {
			return err
		}

		want, err := os.Stat(created)
		if err != nil {
			return err
		}

		if !os.SameFile(got, want) {
			t.Error("the owner changes on another file than the one created")
		}

		if os.Geteuid() == 0 {
			return f.Chown(uid, gid)
		}

		return nil
	}

	if err := state.WriteFileWith(s, filepath.Join(dir, "up.json"), []byte("new"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if got := ownerOf(t, victim); got != before {
		t.Errorf("owner of the link's target = %v, want it still %v", got, before)
	}

	assertFile(t, victim, "victim", 0o644)
	assertFile(t, created, "new", 0o600)
}

// TestSwappedDirectoryGetsNoFile takes the state directory away once its owner is read, and puts a
// link to another directory or nothing in its place: the write stays in the directory that owner
// belongs to, and nothing it does afterwards goes through the path.
func TestSwappedDirectoryGetsNoFile(t *testing.T) {
	t.Parallel()

	for name, link := range map[string]bool{"for a link": true, "for nothing": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			parent, other := t.TempDir(), t.TempDir()
			dir := filepath.Join(parent, "state")

			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}

			var given []owner

			s := asRoot(fileID, &given)
			s.OwnerOf = func(fs.FileInfo) (int, int) {
				err := os.Rename(dir, dir+".moved")
				if link {
					err = errors.Join(err, os.Symlink(other, dir))
				}

				if err != nil {
					t.Error(err)
				}

				return dirID, dirID
			}

			if err := state.WriteFileWith(s, filepath.Join(dir, "up.json"), []byte("new"), 0o600); err != nil {
				t.Errorf("WriteFile: %v", err)
			}

			assertEntries(t, other)
			assertEntries(t, dir+".moved", "up.json")
		})
	}
}

func TestRootGivesTheFileAway(t *testing.T) {
	t.Parallel()
	needsRoot(t)

	tests := []struct {
		name string
		dir  int
		// file owns the file replaced; -1 stands for no file.
		file int
		opts []state.Option
		want int
	}{
		{name: "first write", dir: dirID, file: -1, opts: []state.Option{state.WithInheritedOwner()}, want: dirID},
		{name: "the service's file", dir: 0, file: fileID, opts: []state.Option{state.WithInheritedOwner()}, want: fileID},
		{name: "a file root left", dir: dirID, file: 0, opts: []state.Option{state.WithInheritedOwner()}, want: dirID},
		{name: "without the option", dir: dirID, file: fileID, want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "up.json")

			if err := os.Chown(dir, tt.dir, tt.dir); err != nil {
				t.Fatal(err)
			}

			if tt.file >= 0 {
				writeAt(t, path, "old", 0o600)

				if err := os.Chown(path, tt.file, tt.file); err != nil {
					t.Fatal(err)
				}
			}

			if err := state.SaveJSON(path, "new", tt.opts...); err != nil {
				t.Fatalf("SaveJSON: %v", err)
			}

			if got := ownerOf(t, path).uid; got != tt.want {
				t.Errorf("uid = %d, want %d", got, tt.want)
			}

			assertFile(t, path, "\"new\"\n", 0o600)
		})
	}
}

// TestRootLeavesTheTargetOfALinkAlone replaces a link to a file of root's.
func TestRootLeavesTheTargetOfALinkAlone(t *testing.T) {
	t.Parallel()
	needsRoot(t)

	target := filepath.Join(t.TempDir(), "target")
	writeAt(t, target, "target", 0o600)

	path := filepath.Join(t.TempDir(), "up.json")
	if err := errors.Join(os.Symlink(target, path), os.Lchown(path, linkID, linkID)); err != nil {
		t.Fatal(err)
	}

	if err := state.WriteFile(path, []byte("new"), 0o600, state.WithInheritedOwner()); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if got := ownerOf(t, target).uid; got != 0 {
		t.Errorf("uid of the target = %d, want 0", got)
	}

	assertFile(t, target, "target", 0o600)
	assertFile(t, path, "new", 0o600)

	if got := ownerOf(t, path).uid; got != linkID {
		t.Errorf("uid of the new file = %d, want %d, the link's", got, linkID)
	}
}
