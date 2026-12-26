// The tag matches lock_unix.go, whose systems have a lock to take.

//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package filelock_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"go.vipengele.org/filelock"
)

// serviceID is the uid and gid the tests give a directory. The account need not exist.
const serviceID = 65534

func ownerOf(t *testing.T, path string) (uid, gid int) {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	st := info.Sys().(*syscall.Stat_t)

	return int(st.Uid), int(st.Gid)
}

func root() int { return 0 }

// service is the owner the tests make a directory have, whoever runs them.
func service(fs.FileInfo) (uid, gid int) { return serviceID, serviceID }

func TestInheritedOwnerGivesACreatedFileToTheDirectorysOwner(t *testing.T) {
	t.Parallel()

	takes := map[string]func(filelock.Locker) (func(), error){
		"Lock":    func(l filelock.Locker) (func(), error) { return l.Lock(context.Background()) },
		"TryLock": filelock.Locker.TryLock,
	}

	for name, take := range takes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := lockPath(t)
			calls := 0

			l := filelock.NewWith(path, filelock.WithInheritedOwner(),
				filelock.WithRootCalls(root, service, func(_ *os.File, uid, gid int) error {
					calls++

					if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("stat of the lock path = %v, want nothing there before its owner is set", err)
					}

					if uid != serviceID || gid != serviceID {
						t.Errorf("owner given = %d:%d, want %d:%d", uid, gid, serviceID, serviceID)
					}

					return nil
				}))

			for range 2 {
				unlock, err := take(l)
				if err != nil {
					t.Fatal(err)
				}

				unlock()
			}

			if calls != 1 {
				t.Errorf("owner given %d times, want once, on the creation", calls)
			}
		})
	}
}

// TestRealOwnerCallsGiveTheDirectorysOwner replaces the effective uid alone. The directory is the
// test's own, so any account may make the change of owner. Root, whose own files need none, gives the
// directory to another account first.
func TestRealOwnerCallsGiveTheDirectorysOwner(t *testing.T) {
	t.Parallel()

	path := lockPath(t)
	dir := filepath.Dir(path)

	if os.Getuid() == 0 {
		if err := os.Chown(dir, serviceID, serviceID); err != nil {
			t.Fatal(err)
		}
	}

	lockOrFatal(t, t.Context(), filelock.NewWith(path, filelock.WithInheritedOwner(), filelock.WithEffectiveUID(0)))()

	uid, gid := ownerOf(t, path)
	if wantUID, wantGID := ownerOf(t, dir); uid != wantUID || gid != wantGID {
		t.Errorf("owner = %d:%d, want %d:%d, the owner of the directory", uid, gid, wantUID, wantGID)
	}
}

func TestOwnerIsLeftAlone(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		opts    []filelock.Option
		geteuid func() int
		setUp   func(path string) error
	}{
		{name: "without the option", geteuid: root},
		{
			name:    "not root",
			opts:    []filelock.Option{filelock.WithInheritedOwner()},
			geteuid: func() int { return serviceID },
		},
		{
			name:    "the file exists",
			opts:    []filelock.Option{filelock.WithInheritedOwner()},
			geteuid: root,
			setUp:   func(path string) error { return os.WriteFile(path, nil, 0o600) },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := lockPath(t)

			if tt.setUp != nil {
				if err := tt.setUp(path); err != nil {
					t.Fatal(err)
				}
			}

			l := filelock.NewWith(path, append(tt.opts,
				filelock.WithRootCalls(tt.geteuid, service, func(*os.File, int, int) error {
					t.Error("the owner changes, want it left alone")

					return nil
				}))...)

			lockOrFatal(t, t.Context(), l)()
		})
	}
}

// TestDirectoryOfRootsNeedsNoHandOver takes no step a file system without owners or hard links
// refuses.
func TestDirectoryOfRootsNeedsNoHandOver(t *testing.T) {
	t.Parallel()

	path := lockPath(t)

	l := filelock.NewWith(path, filelock.WithInheritedOwner(),
		filelock.WithRootCalls(root, func(fs.FileInfo) (int, int) { return 0, 0 }, func(*os.File, int, int) error {
			return syscall.EPERM
		}))

	lockOrFatal(t, t.Context(), l)()
}

// TestRootFollowsNoLink puts a link at the lock path, as the account the directory belongs to can.
func TestRootFollowsNoLink(t *testing.T) {
	t.Parallel()

	for name, exists := range map[string]bool{"to a file": true, "to nothing": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path, target := lockPath(t), filepath.Join(t.TempDir(), "target")

			if exists {
				if err := os.WriteFile(target, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}

			l := filelock.NewWith(path, filelock.WithInheritedOwner(),
				filelock.WithRootCalls(root, service, func(*os.File, int, int) error { return nil }))

			unlock, err := l.TryLock()
			if err == nil {
				unlock()
				t.Error("TryLock succeeded through a link that leaves the directory, want an error")
			}

			if _, err := os.Lstat(target); (err == nil) != exists {
				t.Errorf("stat of the link's target = %v, want it as it was", err)
			}
		})
	}
}

func TestRootReportsWhatTheFileSystemRefuses(t *testing.T) {
	t.Parallel()

	for name, base := range map[string]string{
		"no directory":                         "missing/lock",
		"a name too long for a temporary file": strings.Repeat("a", 240),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), base)

			l := filelock.NewWith(path, filelock.WithInheritedOwner(),
				filelock.WithRootCalls(root, service, func(*os.File, int, int) error { return nil }))

			_, err := l.TryLock()
			assertPrefix(t, err, "filelock: open "+path+": ")
		})
	}
}

func TestFailedChownLeavesNoFile(t *testing.T) {
	t.Parallel()

	path := lockPath(t)

	l := filelock.NewWith(path, filelock.WithInheritedOwner(),
		filelock.WithRootCalls(root, service, func(*os.File, int, int) error { return syscall.EPERM }))

	_, err := l.TryLock()
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("TryLock = %v, want an error matching EPERM", err)
	}

	assertPrefix(t, err, "filelock: open "+path+": ")

	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 0 {
		t.Errorf("entries of the directory = %v (%v), want none", entries, err)
	}
}

// TestLockFileCreatedMeanwhileIsUsed lets another process create the lock file between the look for
// it and its creation: its file stays, so both lock the same one.
func TestLockFileCreatedMeanwhileIsUsed(t *testing.T) {
	t.Parallel()

	path := lockPath(t)

	var other func()

	l := filelock.NewWith(path, filelock.WithInheritedOwner(),
		filelock.WithRootCalls(root, service, func(*os.File, int, int) error {
			var err error
			other, err = filelock.New(path).TryLock()

			return err
		}))

	if _, err := l.TryLock(); !errors.Is(err, filelock.ErrLocked) {
		t.Errorf("TryLock = %v, want %v", err, filelock.ErrLocked)
	}

	other()
	lockOrFatal(t, t.Context(), l)()
}

func TestRootGivesTheLockFileAway(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("needs root, to give files to other accounts")
	}

	tests := []struct {
		name string
		opts []filelock.Option
		want int
	}{
		{name: "created", opts: []filelock.Option{filelock.WithInheritedOwner()}, want: serviceID},
		{name: "without the option", want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := lockPath(t)
			if err := os.Chown(filepath.Dir(path), serviceID, serviceID); err != nil {
				t.Fatal(err)
			}

			lockOrFatal(t, t.Context(), filelock.New(path, tt.opts...))()

			if uid, _ := ownerOf(t, path); uid != tt.want {
				t.Errorf("uid = %d, want %d", uid, tt.want)
			}
		})
	}
}
