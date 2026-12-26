//go:build unix

package selfupdate

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// bootPathEnv set to the path of a record makes the test binary boot as the pending version over
// it instead of running the tests.
const bootPathEnv = "SELFUPDATE_TEST_BOOT"

// serviceID is the uid and gid of the unprivileged account the service of these tests runs as.
const serviceID = 65534

func TestMain(m *testing.M) {
	if path, ok := os.LookupEnv(bootPathEnv); ok {
		os.Exit(bootChild(path))
	}

	os.Exit(m.Run())
}

// bootChild judges one boot of newVersion against the record at path and returns the exit code.
func bootChild(path string) int {
	m, err := New(NewFileStore(path), newVersion)
	if err == nil {
		_, err = m.Boot(context.Background())
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	return 0
}

// TestServiceBootsAfterAnUpdateRootRecorded records an update as root and judges its boot in a
// process of the unprivileged account that owns the state directory. It is not parallel: a process
// another test starts while the service binary is copied would inherit the descriptor open for
// writing, and running the copy would then fail with ETXTBSY.
func TestServiceBootsAfterAnUpdateRootRecorded(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, to run a process as another account")
	}

	tests := []struct {
		name string
		// serviceRanFirst boots the service once before the update, so the lock is its own.
		serviceRanFirst bool
	}{
		{name: "the service ran first", serviceRanFirst: true},
		{name: "root creates every file", serviceRanFirst: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			boot, path := serviceState(t)
			store := NewFileStore(path)

			if tt.serviceRanFirst {
				boot()
			}

			rec := pendingRecord()
			m, err := New(store, rec.FromVersion)
			if err != nil {
				t.Fatal(err)
			}

			err = m.Begin(t.Context(), Pending{
				FromVersion: rec.FromVersion, ToVersion: rec.ToVersion, Target: rec.Target, Backup: rec.Backup,
			})
			if err != nil {
				t.Fatalf("Begin as root: %v", err)
			}

			boot()

			if got := load(t, store); got.Status != StatusPending || got.BootAttempts != 1 {
				t.Errorf("record = %+v, want it pending with 1 boot attempt", got)
			}
		})
	}
}

// serviceState returns the path of a record in a 0700 directory serviceID owns, and a function
// that boots newVersion over it as serviceID. The binary it runs is a copy, because the go command
// builds the test binary in a directory only its own account can enter.
func serviceState(t *testing.T) (boot func(), path string) {
	t.Helper()

	base, err := os.MkdirTemp("", "selfupdate-owner-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(base) })

	bin, dir := filepath.Join(base, "service"), filepath.Join(base, "state")

	if err := copyExecutable(bin); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Chown(dir, serviceID, serviceID); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}

	path = filepath.Join(dir, "up.json")

	return func() {
		t.Helper()

		cmd := exec.CommandContext(t.Context(), bin)
		cmd.Dir = base
		cmd.Env = append(os.Environ(), bootPathEnv+"="+path)
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: serviceID, Gid: serviceID}}

		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Boot as uid %d: %v\n%s", serviceID, err, out)
		}
	}, path
}

// copyExecutable copies the running test binary to dst, executable by every account.
func copyExecutable(dst string) error {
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

	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()

		return err
	}

	return out.Close()
}
