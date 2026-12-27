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

// ownedInfo is a FileInfo whose file belongs to uid and gid.
type ownedInfo struct {
	os.FileInfo
	uid, gid int
}

func (i ownedInfo) Sys() any {
	return &syscall.Stat_t{Uid: uint32(i.uid), Gid: uint32(i.gid)}
}

// TestInstallKeepsTheOwner installs over an executable of uid 1000 and gid 1000 through a chown that
// changes nothing.
func TestInstallKeepsTheOwner(t *testing.T) {
	t.Parallel()

	errOther := errors.New("chown failed")
	refused := &os.PathError{Op: "lchown", Path: "staged", Err: syscall.EPERM}

	tests := []struct {
		name string
		euid int
		// uid and gid are the staged file's.
		uid, gid int
		chownErr error
		// chown is the owner the staged file is given, empty when none is.
		chown string
		// want is the error of the install, nil when it succeeds.
		want error
	}{
		{name: "root", chown: "1000:1000"},
		{name: "root, the group alone differs", uid: 1000, chown: "1000:1000"},
		{name: "root, the uid alone differs", gid: 1000, chown: "1000:1000"},
		{name: "root, the same owner", uid: 1000, gid: 1000},
		{name: "root refused", chownErr: refused, chown: "1000:1000", want: refused},
		{name: "a user, the group differs", euid: 1001, uid: 1001, gid: 1001, chown: "1001:1000"},
		{name: "a user, the uid alone differs", euid: 1001, uid: 1001, gid: 1000},
		{name: "a user refused", euid: 1001, uid: 1001, gid: 1001, chownErr: refused, chown: "1001:1000"},
		{
			name: "a user, another failure", euid: 1001, uid: 1001, gid: 1001,
			chownErr: errOther, chown: "1001:1000", want: errOther,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fx := newInstallFixture(t)
			name := fx.staged.Name()
			log := &stepLog{}
			s := loggedSteps(log)

			s.geteuid = func() int { return tt.euid }
			s.stat = func(path string) (os.FileInfo, error) {
				info, err := os.Stat(path)
				return ownedInfo{info, 1000, 1000}, err
			}
			s.lstat = func(path string) (os.FileInfo, error) {
				info, err := os.Lstat(path)
				return ownedInfo{info, tt.uid, tt.gid}, err
			}
			s.lchown = func(path string, uid, gid int) error {
				log.add(fmt.Sprintf("chown %s %d:%d", filepath.Base(path), uid, gid))
				return tt.chownErr
			}

			_, err := fx.config.install(fx.staged, s)

			staged := filepath.Base(name)

			var want []string
			if tt.chown != "" {
				want = append(want, "chown "+staged+" "+tt.chown)
			}

			if tt.want == nil {
				want = append(want, "chmod "+staged, "rename atk atk.old", "rename "+staged+" atk")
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
			}

			if got := readFile(t, fx.exe); got != "old" {
				t.Errorf("executable holds %q, want %q", got, "old")
			}

			assertMissing(t, fx.exe+backupSuffix)
			assertMissing(t, name)
		})
	}
}

func TestInstallStagedOwnerUnreadable(t *testing.T) {
	t.Parallel()

	errLstat := errors.New("lstat failed")
	fx := newInstallFixture(t)
	name := fx.staged.Name()

	s := defaultSteps()
	s.lstat = func(string) (os.FileInfo, error) { return nil, errLstat }

	if _, err := fx.config.install(fx.staged, s); !errors.Is(err, errLstat) {
		t.Errorf("install = %v, want it to wrap %v", err, errLstat)
	}

	if got := readFile(t, fx.exe); got != "old" {
		t.Errorf("executable holds %q, want %q", got, "old")
	}

	assertMissing(t, name)
}

// TestRootGivesNoLinkTargetAway puts a symbolic link to a file of root's at the staged file's path
// just before Install changes its owner.
func TestRootGivesNoLinkTargetAway(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, to give a file to another account")
	}

	fx := newInstallFixture(t)
	name := fx.staged.Name()
	victim := filepath.Join(t.TempDir(), "victim")

	if err := errors.Join(os.WriteFile(victim, nil, 0o600), os.Chown(fx.exe, userID, userID)); err != nil {
		t.Fatal(err)
	}

	s := defaultSteps()
	chowned := false
	lchown := s.lchown
	s.lchown = func(path string, uid, gid int) error {
		chowned = true
		return errors.Join(os.Remove(name), os.Symlink(victim, name), lchown(path, uid, gid))
	}

	if _, err := fx.config.install(fx.staged, s); err != nil || !chowned {
		t.Fatalf("install = %v, chown called %t", err, chowned)
	}

	if uid, err := ownerOf(victim); err != nil || uid != 0 {
		t.Errorf("the link's target belongs to uid %d, %v, want 0", uid, err)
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
