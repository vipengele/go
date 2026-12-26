// The tag matches lock_unix.go, whose systems have a lock to take.

//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package filelock_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
			wantUID, wantGID := ownerOf(t, filepath.Dir(path))
			calls := 0

			l := filelock.NewWith(path, filelock.WithInheritedOwner(),
				filelock.WithRootCalls(root, func(f *os.File, uid, gid int) error {
					calls++

					created, err := os.Stat(path)
					if err != nil {
						return err
					}

					if got, err := f.Stat(); err != nil || !os.SameFile(got, created) {
						t.Errorf("the owner changes on another file than the one created (stat error %v)", err)
					}

					if uid != wantUID || gid != wantGID {
						t.Errorf("owner given = %d:%d, want %d:%d", uid, gid, wantUID, wantGID)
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
		{
			name:    "a link to a file",
			opts:    []filelock.Option{filelock.WithInheritedOwner()},
			geteuid: root,
			setUp: func(path string) error {
				return errors.Join(os.WriteFile(path+".target", nil, 0o600), os.Symlink(path+".target", path))
			},
		},
		{
			name:    "a link to nothing",
			opts:    []filelock.Option{filelock.WithInheritedOwner()},
			geteuid: root,
			setUp:   func(path string) error { return os.Symlink(path+".target", path) },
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
				filelock.WithRootCalls(tt.geteuid, func(*os.File, int, int) error {
					t.Error("the owner changes, want it left alone")

					return nil
				}))...)

			lockOrFatal(t, t.Context(), l)()
		})
	}
}

// TestFailedChownRemovesTheCreatedFile also puts another directory in the place of the lock's
// before the change of owner fails: the file created is removed and the other directory's is not.
func TestFailedChownRemovesTheCreatedFile(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "state")
	path, moved := filepath.Join(dir, "lock"), dir+".moved"

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	l := filelock.NewWith(path, filelock.WithInheritedOwner(),
		filelock.WithRootCalls(root, func(*os.File, int, int) error {
			return errors.Join(syscall.EPERM, os.Rename(dir, moved), os.Mkdir(dir, 0o700),
				os.WriteFile(path, nil, 0o600))
		}))

	_, err := l.TryLock()
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("TryLock = %v, want an error matching EPERM", err)
	}

	assertPrefix(t, err, "filelock: open "+path+": ")

	if _, err := os.Lstat(filepath.Join(moved, "lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat of the created lock file = %v, want it removed", err)
	}

	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the file of the other directory: %v", err)
	}
}

func TestRootGivesTheLockFileAway(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("needs root, to give files to other accounts")
	}

	// target is a file of root's that a link at the lock path names.
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		link bool
		opts []filelock.Option
		want int
	}{
		{name: "created", opts: []filelock.Option{filelock.WithInheritedOwner()}, want: serviceID},
		{name: "without the option", want: 0},
		{name: "a link", link: true, opts: []filelock.Option{filelock.WithInheritedOwner()}, want: serviceID},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := lockPath(t)
			if err := os.Chown(filepath.Dir(path), serviceID, serviceID); err != nil {
				t.Fatal(err)
			}

			if tt.link {
				if err := errors.Join(os.Symlink(target, path), os.Lchown(path, serviceID, serviceID)); err != nil {
					t.Fatal(err)
				}
			}

			lockOrFatal(t, t.Context(), filelock.New(path, tt.opts...))()

			if uid, _ := ownerOf(t, path); uid != tt.want {
				t.Errorf("uid = %d, want %d", uid, tt.want)
			}

			if uid, _ := ownerOf(t, target); uid != 0 {
				t.Errorf("uid of the link's target = %d, want 0", uid)
			}
		})
	}
}
