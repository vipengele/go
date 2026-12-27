//go:build unix

package update

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// TestInstallKeepsTheOwner installs over an executable of uid 1000 and gid 1000 through a chown that
// changes nothing.
func TestInstallKeepsTheOwner(t *testing.T) {
	t.Parallel()

	errOther := errors.New("chown failed")
	refused := &os.PathError{Op: "chown", Path: "staged", Err: syscall.EPERM}

	tests := []struct {
		name string
		euid int
		// uid and gid are the staged file's.
		uid, gid int
		chownErr error
		// given is what the staged file is given, in order.
		given []string
		// want is the error of the install, nil when it succeeds.
		want error
	}{
		{name: "root", given: []string{"chown 0:1000", "chmod 775", "chown 1000:1000"}},
		{name: "root, the group alone differs", uid: 1000, given: []string{"chown 1000:1000", "chmod 775"}},
		{name: "root, the uid alone differs", gid: 1000, given: []string{"chmod 775", "chown 1000:1000"}},
		{name: "root, the same owner", uid: 1000, gid: 1000, given: []string{"chmod 775"}},
		{name: "root refused the group", chownErr: refused, given: []string{"chown 0:1000"}, want: refused},
		{
			name: "root refused the uid", gid: 1000, chownErr: refused,
			given: []string{"chmod 775", "chown 1000:1000"}, want: refused,
		},
		{name: "root, another failure", chownErr: errOther, given: []string{"chown 0:1000"}, want: errOther},
		{
			name: "root of a user namespace that does not map the ids", chownErr: syscall.EINVAL,
			given: []string{"chown 0:1000", "chmod 755", "chown 1000:0"},
		},
		{
			name: "a user, the group differs", euid: 1001, uid: 1001, gid: 1001,
			given: []string{"chown 1001:1000", "chmod 775"},
		},
		{name: "a user, the uid alone differs", euid: 1001, uid: 1001, gid: 1000, given: []string{"chmod 775"}},
		{
			name: "a user refused", euid: 1001, uid: 1001, gid: 1001, chownErr: refused,
			given: []string{"chown 1001:1000", "chmod 755"},
		},
		{
			name: "a user of a user namespace that does not map the group", euid: 1001, uid: 1001, gid: 1001,
			chownErr: syscall.EINVAL, given: []string{"chown 1001:1000", "chmod 755"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fx := newInstallFixture(t)
			name := fx.staged.Name()
			log := &stepLog{}
			s := loggedSteps(log)

			if err := os.Chmod(fx.exe, 0o775); err != nil {
				t.Fatal(err)
			}

			s.geteuid = func() int { return tt.euid }
			s.ownerIDs = func(info os.FileInfo) (uid, gid int) {
				if info.Name() == filepath.Base(fx.exe) {
					return 1000, 1000
				}

				return tt.uid, tt.gid
			}
			s.chown = func(_ *os.File, uid, gid int) error {
				log.add(fmt.Sprintf("chown %d:%d", uid, gid))
				return tt.chownErr
			}
			s.chmod = func(_ *os.File, mode os.FileMode) error {
				log.add(fmt.Sprintf("chmod %o", mode))
				return nil
			}

			_, err := fx.config.install(fx.staged, s)

			staged := filepath.Base(name)

			want := slices.Clone(tt.given)
			if tt.want == nil {
				want = append(want, "rename atk atk.old", "rename "+staged+" atk")
			} else {
				want = append(want, "remove "+staged)
			}

			if got := log.list(); !slices.Equal(got, want) {
				t.Errorf("steps = %q, want %q", got, want)
			}

			if tt.want == nil {
				if err != nil {
					t.Errorf("install = %v, want nil", err)
				}

				return
			}

			if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), "chown") {
				t.Errorf("install = %v, want a chown failing with %v", err, tt.want)
			}

			if perr := (*PermissionError)(nil); errors.As(err, &perr) != (tt.want == refused) {
				t.Errorf("install = %v, want a *PermissionError only for a refusal", err)
			} else if perr != nil && perr.Hint != ownerHint {
				t.Errorf("Hint = %q, want %q", perr.Hint, ownerHint)
			}

			if got := readFile(t, fx.exe); got != "old" {
				t.Errorf("executable holds %q, want %q", got, "old")
			}

			assertMissing(t, fx.exe+backupSuffix)
			assertMissing(t, name)
		})
	}
}

// TestInstallRefusesAFileInTheStagedPlace puts another file at the staged file's path, as an account
// that can write to the directory could, before a preflight that refuses it, once a preflight has
// closed the staged file, or with no preflight at all. The new file never has the inode number of the staged one, which a file system that reuses
// numbers would give it were the staged file not still open.
func TestInstallRefusesAFileInTheStagedPlace(t *testing.T) {
	t.Parallel()

	replace := map[string]func(victim, path string) error{
		"symbolic link": os.Symlink,
		"hard link":     os.Link,
		"new file":      func(_, path string) error { return os.WriteFile(path, nil, 0o600) },
		"nothing":       func(string, string) error { return nil },
	}

	for name, put := range replace {
		for _, preflight := range []string{"none", "before", "after"} {
			t.Run(fmt.Sprintf("%s, preflight %s", name, preflight), func(t *testing.T) {
				t.Parallel()

				fx := newInstallFixture(t)
				staged := fx.staged.Name()
				victim := filepath.Join(fx.dir, "victim")

				if err := os.WriteFile(victim, nil, 0o600); err != nil {
					t.Fatal(err)
				}

				if preflight == "before" {
					if err := fx.staged.pinFile(); err != nil {
						t.Fatal(err)
					}
				}

				if err := errors.Join(os.Remove(staged), put(victim, staged)); err != nil {
					t.Fatal(err)
				}

				if preflight == "after" {
					if err := fx.staged.pinFile(); err == nil {
						t.Error("pinFile = nil, want a refusal")
					}
				}

				log := &stepLog{}
				s := loggedSteps(log)
				s.geteuid = func() int { return 0 }
				s.ownerIDs = func(info os.FileInfo) (uid, gid int) { return len(info.Name()), 0 }
				s.chown = func(*os.File, int, int) error {
					log.add("chown")
					return nil
				}

				if _, err := fx.config.install(fx.staged, s); err == nil {
					t.Error("install = nil, want a refusal")
				}

				if got, want := log.list(), []string{"remove " + filepath.Base(staged)}; !slices.Equal(got, want) {
					t.Errorf("steps = %q, want %q", got, want)
				}

				if info, err := os.Stat(victim); err != nil || info.Mode() != 0o600 {
					t.Errorf("the link's target = %v, %v, want mode 0600", info, err)
				}

				if got := readFile(t, fx.exe); got != "old" {
					t.Errorf("executable holds %q, want %q", got, "old")
				}

				assertMissing(t, staged)
			})
		}
	}
}

// TestStagedPinIsClosed checks that settling a pinned staged file leaves no descriptor open.
func TestStagedPinIsClosed(t *testing.T) {
	t.Parallel()

	for name, settle := range map[string]func(*Staged) error{"Keep": (*Staged).Keep, "Discard": (*Staged).Discard} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := stageBinary(t, t.TempDir(), "new")
			if err := errors.Join(s.pinFile(), settle(s)); err != nil {
				t.Fatal(err)
			}

			if _, err := s.pin.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("pin: %v, want it closed", err)
			}
		})
	}
}

// TestRootLeavesTheBinaryRunnable installs as root over an executable only the user, or the user's
// group, may run, and runs the new binary and the one rolled back to as the user. It is not
// parallel: a process another test starts while a binary is written would inherit the descriptor
// open for writing, and running the binary would then fail with ETXTBSY.
func TestRootLeavesTheBinaryRunnable(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, to run a process as another account")
	}

	tests := []struct {
		name string
		uid  int
		mode os.FileMode
	}{
		{name: "the user's alone", uid: userID, mode: 0o700},
		{name: "the user's and its group's", uid: userID, mode: 0o750},
		{name: "root's, for the user's group", uid: 0, mode: 0o750},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// t.TempDir is under a directory only root can enter.
			tmp, err := os.MkdirTemp("", "update-owner-")
			if err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { _ = os.RemoveAll(tmp) })

			dir := resolvedDir(t, tmp)
			exe := filepath.Join(dir, "atk")

			if err := errors.Join(
				os.Chmod(dir, 0o755), os.WriteFile(exe, []byte("#!/bin/sh\necho old\n"), 0o700),
				os.Chown(exe, tt.uid, userID), os.Chmod(exe, tt.mode),
			); err != nil {
				t.Fatal(err)
			}

			assertUserRuns := func(want string) {
				t.Helper()

				cmd := exec.CommandContext(t.Context(), exe)
				cmd.Dir = dir
				cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: userID, Gid: userID}}

				if out, err := cmd.CombinedOutput(); err != nil || string(out) != want+"\n" {
					t.Errorf("run as uid %d = %q, %v, want %q", userID, out, err, want)
				}

				info, err := os.Stat(exe)
				if err != nil {
					t.Fatal(err)
				}

				st := info.Sys().(*syscall.Stat_t)
				if int(st.Uid) != tt.uid || st.Gid != userID || info.Mode() != tt.mode {
					t.Errorf("executable = %d:%d %v, want %d:%d %v", st.Uid, st.Gid, info.Mode(), tt.uid, userID, tt.mode)
				}
			}

			assertUserRuns("old")

			inst, err := executableConfig(t, exe).Install(stageBinary(t, dir, "#!/bin/sh\necho new\n"))
			if err != nil {
				t.Fatalf("Install: %v", err)
			}

			assertUserRuns("new")

			if err := inst.Rollback(); err != nil {
				t.Fatalf("Rollback: %v", err)
			}

			assertUserRuns("old")
		})
	}
}
