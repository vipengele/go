//go:build unix

package daemoncmd_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"go.vipengele.org/daemon"
	"go.vipengele.org/daemon/selfupdate"
	"go.vipengele.org/daemon/service"
)

// The variables that make the test binary run one boot of the service in place of the tests:
// serviceRecordEnv is the path of the record, serviceVersionEnv the version of the build that boots,
// and serviceWorksEnv is set for a build that confirms itself.
const (
	serviceRecordEnv  = "DAEMONCMD_TEST_RECORD"
	serviceVersionEnv = "DAEMONCMD_TEST_VERSION"
	serviceWorksEnv   = "DAEMONCMD_TEST_WORKS"
)

// serviceID is the uid and gid of the unprivileged account the service of the root test runs as.
const serviceID = 65534

func TestMain(m *testing.M) {
	if path, ok := os.LookupEnv(serviceRecordEnv); ok {
		os.Exit(bootService(path, os.Getenv(serviceVersionEnv), os.Getenv(serviceWorksEnv) != ""))
	}
	os.Exit(m.Run())
}

// bootService judges one boot of version against the record at path and confirms the update when
// works is set. It returns the exit code.
func bootService(path, version string, works bool) int {
	m, err := selfupdate.New(selfupdate.NewFileStore(path), version)
	if err == nil {
		_, err = m.Boot(context.Background())
	}
	if err == nil && works {
		if err = m.Confirm(context.Background()); errors.Is(err, daemon.ErrBackupKept) {
			err = nil
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// TestRootSettlesTheUpdateOfAnUnprivilegedService runs update as root for a service whose account
// owns the record and may not write in the directory of the binary, and boots each build of the
// service in a process of that account.
func TestRootSettlesTheUpdateOfAnUnprivilegedService(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, to run a process as another account")
	}

	for name, works := range map[string]string{"a build that fails": "", "a build that works": "1"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			program, record := unprivilegedService(t, &f)
			boot := func(times int) func() {
				return func() {
					version := toVersion
					if got, err := os.ReadFile(f.exe); err == nil && string(got) == "old" {
						version = fromVersion
					}
					for range times {
						// A boot that fails is one the service manager follows with another.
						out, err := asService(t, program, serviceRecordEnv+"="+record, serviceVersionEnv+"="+version,
							serviceWorksEnv+"="+works).CombinedOutput()
						t.Logf("boot of %s: %v %s", version, err, out)
					}
				}
			}
			mgr := newSequence(nil, service.StateRunning)
			// The fourth boot passes the default limit of three.
			mgr.on = map[string]func(){"Restart": boot(4), "Start": boot(1)}

			r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
			if works != "" {
				if r.err != nil {
					t.Fatalf("Run error = %v, want nil", r.err)
				}
				f.assertInstalled(t)
				if _, err := os.Lstat(f.exe + ".old"); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("Lstat of the backup = %v, want none", err)
				}
				return
			}
			if r.err == nil {
				t.Fatal("Run error = nil, want one")
			}
			assertContains(t, "error", r.err.Error(), "the previous version is back", "the service cannot put the previous binary back")
			assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart", "Stop", "Start")
			assertRestored(t, f, "exceeds the limit of 3")
		})
	}
}

// unprivilegedService moves the executable of f to a directory only root can write in, and its record
// to one serviceID owns. It returns the path of the program that boots the service, which is a copy
// of the test binary because the go command builds that in a directory only its own account can
// enter, and the path of the record.
func unprivilegedService(t *testing.T, f *updateFixture) (program, record string) {
	t.Helper()
	base, err := os.MkdirTemp("", "daemoncmd-root-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	bin, state := filepath.Join(base, "bin"), filepath.Join(base, "state")
	program, record = filepath.Join(base, "service"), filepath.Join(state, "update.json")
	exe := filepath.Join(bin, updateName)
	err = errors.Join(
		os.Chmod(base, 0o755),
		os.Mkdir(bin, 0o755),
		os.WriteFile(exe, []byte("old"), 0o755),
		os.Mkdir(state, 0o700),
		os.Chown(state, serviceID, serviceID),
		copyTestBinary(program),
	)
	if err != nil {
		t.Fatal(err)
	}

	f.exe = exe
	f.cfg.Executable = func() (string, error) { return exe, nil }
	f.store = selfupdate.NewFileStore(record)
	f.machine = f.build(t, fromVersion)
	return program, record
}

// asService returns the command that runs program with env added as serviceID.
func asService(t *testing.T, program string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), program)
	cmd.Dir = filepath.Dir(program)
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: serviceID, Gid: serviceID}}
	return cmd
}

// copyTestBinary copies the running test binary to dst, executable by every account.
func copyTestBinary(dst string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}
