//go:build unix

package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"go.vipengele.org/filelock"
)

// userStateDirEnv set to a state directory makes the test binary use it as the tool's user does
// instead of running the tests.
const userStateDirEnv = "UPDATE_TEST_USER_STATE_DIR"

// userID is the uid and gid of the unprivileged account these tests call the user.
const userID = 65534

func TestMain(m *testing.M) {
	if dir, ok := os.LookupEnv(userStateDirEnv); ok {
		if err := useStateDir(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		os.Exit(0)
	}

	os.Exit(m.Run())
}

// useStateDir does with dir what a tool does: it judges a tag against the watermark, saves the
// state under the lock and keeps a response in the cache.
func useStateDir(dir string) error {
	ctx := context.Background()
	c := validConfig("")
	c.StateDir = dir

	r, err := c.resolve()
	if err != nil {
		return err
	}

	guardErr := r.CheckDowngrade(ctx, dlTag)

	unlock, lockErr := r.Locker.Lock(ctx)
	if lockErr == nil {
		defer unlock()
	}

	return errors.Join(guardErr, lockErr,
		r.StateStore.Save(ctx, State{LatestVersion: dlTag}),
		NewFileResponseCache(dir).Put(ctx, "https://a.test", CachedResponse{ETag: `"a"`}))
}

// rootFixture is an [applyFixture] whose StateDir is the default one under a home directory owner
// owns, with every directory above that home root's. The function it returns uses the StateDir in a
// process of the user. The binary that process runs is a copy, because the go command builds the
// test binary in a directory only its own account can enter.
func rootFixture(t *testing.T, owner int) (f applyFixture, asUser func()) {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("needs root, to run a process as another account")
	}

	base, err := os.MkdirTemp("", "update-statedir-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(base) })

	bin, home := filepath.Join(base, "tool"), filepath.Join(base, "home")

	if err := errors.Join(
		copyExecutable(bin), os.Mkdir(home, 0o700), os.Chown(home, owner, owner), os.Chmod(base, 0o755),
	); err != nil {
		t.Fatal(err)
	}

	f = newApplyFixture(t)
	f.home = home
	f.cfg.UserHomeDir = func() (string, error) { return home, nil }
	dir := f.stateDir(t)

	return f, func() {
		t.Helper()

		cmd := exec.CommandContext(t.Context(), bin)
		cmd.Dir = base
		cmd.Env = append(os.Environ(), userStateDirEnv+"="+dir)
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: userID, Gid: userID}}

		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("state directory used as uid %d: %v\n%s", userID, err, out)
		}
	}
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

	_, err = io.Copy(out, in)

	return errors.Join(err, out.Close())
}

// checkLatest asks a GitHubSource over the response cache of the StateDir for the latest release.
func (f applyFixture) checkLatest(t *testing.T) {
	t.Helper()

	h := &etagHandler{etag: `"one"`, body: apiReleaseJSON(dlTag)}
	src := newFakeGitHub(t, respond(http.StatusOK, ""), h.ServeHTTP).source()
	src.Cache = NewFileResponseCache(f.stateDir(t))

	if rel, err := src.Latest(t.Context(), Stable); err != nil || rel.Tag != dlTag {
		t.Fatalf("Latest = %q, %v, want %q", rel.Tag, err, dlTag)
	}
}

// TestRootLeavesTheUsersStateUsable runs the tool as root with the user's home directory kept, as
// sudo -E does, and then as the user. It is not parallel: a process another test starts while the
// tool's binary is copied would inherit the descriptor open for writing, and running the copy would
// then fail with ETXTBSY.
func TestRootLeavesTheUsersStateUsable(t *testing.T) {
	tests := []struct {
		name string
		// userRanFirst uses the state directory as the user before root does, so it and what it
		// holds are the user's.
		userRanFirst bool
		asRoot       func(applyFixture, *testing.T)
	}{
		{
			name: "an update after the user ran the tool", userRanFirst: true,
			asRoot: func(f applyFixture, t *testing.T) { f.checkLatest(t); f.apply(t) },
		},
		{
			name:   "an update with no state directory",
			asRoot: func(f applyFixture, t *testing.T) { f.checkLatest(t); f.apply(t) },
		},
		{name: "a check alone with no state directory", asRoot: applyFixture.checkLatest},
		{
			name: "an update under a Locker of the tool's own",
			asRoot: func(f applyFixture, t *testing.T) {
				f.cfg.Locker = filelock.New(filepath.Join(t.TempDir(), lockFileName))
				f.apply(t)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, asUser := rootFixture(t, userID)

			if tt.userRanFirst {
				asUser()
			}

			tt.asRoot(f, t)
			asUser()
		})
	}
}

// TestRootRecordsInItsOwnHome is not parallel, for the reason TestRootLeavesTheUsersStateUsable
// gives.
func TestRootRecordsInItsOwnHome(t *testing.T) {
	f, _ := rootFixture(t, 0)

	f.checkLatest(t)
	f.apply(t)

	st, err := (&fileStore{dir: f.stateDir(t)}).Load(t.Context())
	if err != nil || st.HighestApplied != dlTag {
		t.Errorf("HighestApplied = %q, %v, want %q", st.HighestApplied, err, dlTag)
	}

	if _, err := os.Stat(filepath.Join(f.stateDir(t), cacheFileName)); err != nil {
		t.Errorf("response cache: %v", err)
	}
}

func TestCheckStateDirOwner(t *testing.T) {
	t.Parallel()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	errStat := errors.New("stat failed")

	tests := []struct {
		name string
		euid int
		dir  string
		// owners is the uid of each directory that exists.
		owners map[string]int
		// refused is the directory the error names, empty when dir passes.
		refused string
	}{
		{name: "root's own", dir: "/h/state", owners: map[string]int{"/": 0, "/h": 0, "/h/state": 0}},
		{name: "missing under root's own", dir: "/h/a/b", owners: map[string]int{"/": 0, "/h": 0}},
		{name: "the user's", dir: "/h/state", owners: map[string]int{"/": 0, "/h": 0, "/h/state": userID}, refused: "/h/state"},
		{name: "missing under the user's", dir: "/h/a/b", owners: map[string]int{"/": 0, "/h": userID}, refused: "/h"},
		{name: "root's under the user's", dir: "/h/a/b", owners: map[string]int{"/": 0, "/h": userID, "/h/a": 0, "/h/a/b": 0}, refused: "/h"},
		{name: "relative in the user's", dir: "state", owners: map[string]int{"/": 0, wd: userID}, refused: wd},
		{name: "the user's as the user", euid: userID, dir: "/h/state", owners: map[string]int{"/h/state": userID}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := checkStateDirOwner(tt.dir, tt.euid, func(path string) (int, error) {
				uid, ok := tt.owners[path]
				if !ok {
					return 0, fs.ErrNotExist
				}

				return uid, nil
			})

			if tt.refused == "" {
				if err != nil {
					t.Errorf("error = %v, want nil", err)
				}

				return
			}

			if want := fmt.Sprintf(" %s, which belongs to uid %d", tt.refused, userID); err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Errorf("error = %v, want one ending %q", err, want)
			}
		})
	}

	t.Run("an owner that cannot be read", func(t *testing.T) {
		t.Parallel()

		if err := checkStateDirOwner("/h", 0, func(string) (int, error) { return 0, errStat }); !errors.Is(err, errStat) {
			t.Errorf("error = %v, want %v", err, errStat)
		}
	})
}
