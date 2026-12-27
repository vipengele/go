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
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.vipengele.org/cli/state"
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

// TestRootReadsNoStateOfTheUser runs as root over a StateDir the user owns and has written in. It is
// not parallel, for the reason TestRootLeavesTheUsersStateUsable gives.
func TestRootReadsNoStateOfTheUser(t *testing.T) {
	const poisoned = "v9.9.9"

	t.Run("a cached body under the ETag of the server's own", func(t *testing.T) {
		f, asUser := rootFixture(t, userID)
		asUser()

		h := &etagHandler{etag: `"one"`, body: apiReleaseJSON(dlTag)}
		gh := newFakeGitHub(t, respond(http.StatusOK, ""), h.ServeHTTP)
		src := gh.source()
		src.Cache = NewFileResponseCache(f.stateDir(t))

		if err := state.SaveJSON(filepath.Join(f.stateDir(t), cacheFileName), cacheFile{
			Entries: map[string]CachedResponse{
				gh.server.URL + apiPath: {ETag: h.etag, Body: []byte(apiReleaseJSON(poisoned))},
			},
		}); err != nil {
			t.Fatal(err)
		}

		if rel, err := src.Latest(t.Context(), Stable); err != nil || rel.Tag != dlTag {
			t.Errorf("Latest = %q, %v, want %q", rel.Tag, err, dlTag)
		}

		if got := h.ifNoneMatch(); !slices.Equal(got, []string{""}) {
			t.Errorf("If-None-Match = %q, want one request without it", got)
		}
	})

	t.Run("named pipes", func(t *testing.T) {
		f, asUser := rootFixture(t, userID)
		asUser()

		for _, name := range []string{stateFileName, cacheFileName} {
			path := filepath.Join(f.stateDir(t), name)
			if err := errors.Join(os.Remove(path), syscall.Mkfifo(path, 0o600)); err != nil {
				t.Fatal(err)
			}
		}

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		f.cfg.Version = dlTag

		var down *DowngradeError
		if err := f.cfg.CheckDowngrade(ctx, "v0.0.1"); !errors.As(err, &down) || down.Floor != dlTag {
			t.Errorf("CheckDowngrade = %v, want *DowngradeError with Floor %s", err, dlTag)
		}

		if _, ok := NewFileResponseCache(f.stateDir(t)).Get(ctx, "https://a.test"); ok || ctx.Err() != nil {
			t.Errorf("Get = %t, context: %v, want a miss that does not wait", ok, ctx.Err())
		}
	})

	t.Run("a link to itself", func(t *testing.T) {
		f, asUser := rootFixture(t, userID)
		asUser()

		dir := f.stateDir(t)
		if err := errors.Join(os.RemoveAll(dir), os.Symlink(dir, dir)); err != nil {
			t.Fatal(err)
		}

		if err := f.cfg.CheckDowngrade(t.Context(), dlTag); err != nil {
			t.Errorf("CheckDowngrade = %v, want nil", err)
		}
	})

	t.Run("a release to announce", func(t *testing.T) {
		f, asUser := rootFixture(t, userID)
		asUser()

		c := bgConfig(t, f.srv, nil)
		c.StateStore, c.Locker, c.StateDir = nil, nil, f.stateDir(t)

		if err := state.SaveJSON(filepath.Join(c.StateDir, stateFileName), State{LatestVersion: poisoned}); err != nil {
			t.Fatal(err)
		}

		k, err := c.Start(t.Context())
		if err != nil || k == nil {
			t.Fatalf("Start = %v, %v, want a check", k, err)
		}

		k.Finish()

		if n, ok := k.Notice(); ok {
			t.Errorf("Notice = %v, want none", n)
		}

		if got := f.requests(); got != 0 {
			t.Errorf("requests = %d, want none", got)
		}
	})
}

// TestMakeStateDirAs makes the directory state under a temporary directory, by a relative path when
// relative is set, with an owner given to each directory.
func TestMakeStateDirAs(t *testing.T) {
	tests := []struct {
		name     string
		euid     int
		relative bool
		// parent and dir are the uids of the directory above the StateDir and of the StateDir. Every
		// other directory is root's.
		parent, dir int
		// refused is the directory the error names, "parent" or "dir", empty when the StateDir is made.
		refused string
	}{
		{name: "root's own"},
		{name: "the user's", dir: userID, refused: "dir"},
		{name: "root's under the user's", parent: userID, refused: "parent"},
		{name: "relative under the user's", relative: true, parent: userID, refused: "parent"},
		{name: "the user's as the user", euid: userID, parent: userID, dir: userID},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parent := resolvedDir(t, t.TempDir())
			dir := filepath.Join(parent, "state")
			t.Chdir(parent)

			arg := dir
			if tt.relative {
				arg = "state"
			}

			err := makeStateDirAs(arg, tt.euid, func(path string) (int, error) {
				switch path {
				case parent:
					return tt.parent, nil
				case dir:
					return tt.dir, nil
				default:
					return 0, nil
				}
			})
			_, statErr := os.Stat(dir)

			if tt.refused == "" {
				if err != nil || statErr != nil {
					t.Errorf("error = %v, directory: %v, want it made", err, statErr)
				}

				return
			}

			named := map[string]string{"parent": parent, "dir": dir}[tt.refused]
			if want := fmt.Sprintf(" %s, which belongs to uid %d", named, userID); err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Errorf("error = %v, want one ending %q", err, want)
			}

			if !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("refused directory: %v, want it missing", statErr)
			}
		})
	}
}

// TestMakeStateDirAsPassesOverAMissingDirectory reads the real owners, so the nearest existing
// directory above the StateDir, which the test's account owns, decides.
func TestMakeStateDirAsPassesOverAMissingDirectory(t *testing.T) {
	t.Parallel()

	parent := resolvedDir(t, t.TempDir())
	if os.Geteuid() == 0 {
		if err := os.Chown(parent, userID, userID); err != nil {
			t.Fatal(err)
		}
	}

	err := makeStateDirAs(filepath.Join(parent, "a", "b"), 0, ownerOf)
	if err == nil || !strings.Contains(err.Error(), " "+parent+", ") {
		t.Errorf("error = %v, want one naming %s", err, parent)
	}

	if _, err := os.Stat(filepath.Join(parent, "a")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("refused directory: %v, want it missing", err)
	}
}

// TestLoadStateFileAs loads a state file that is there, so a zero State is one that was not read.
func TestLoadStateFileAs(t *testing.T) {
	t.Parallel()

	dir := resolvedDir(t, t.TempDir())
	want := State{LatestVersion: dlTag}

	if err := state.SaveJSON(filepath.Join(dir, stateFileName), want); err != nil {
		t.Fatal(err)
	}

	errStat := errors.New("stat failed")

	tests := []struct {
		name string
		euid int
		// dirErr is the error reading the owner of the StateDir, and above the owner of every directory
		// above it. The StateDir is root's.
		dirErr  error
		above   int
		want    State
		wantErr error
	}{
		{name: "root's own", want: want},
		{name: "under the user's", above: userID},
		{name: "under the user's as the user", euid: userID, above: userID, want: want},
		{name: "an owner that cannot be read", dirErr: errStat, wantErr: errStat},
		{name: "an owner that cannot be read under the user's", dirErr: errStat, above: userID},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := loadStateFileAs[State](dir, stateFileName, tt.euid, func(path string) (int, error) {
				if path == dir {
					return 0, tt.dirErr
				}

				return tt.above, nil
			})
			if got != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("loadStateFileAs = %+v, %v, want %+v, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestMakeStateDirAsRefusesWhatItCannotJudge(t *testing.T) {
	t.Run("an owner that cannot be read", func(t *testing.T) {
		errStat := errors.New("stat failed")

		err := makeStateDirAs(t.TempDir(), 0, func(string) (int, error) { return 0, errStat })
		if !errors.Is(err, errStat) {
			t.Errorf("error = %v, want %v", err, errStat)
		}
	})

	t.Run("a relative path in a working directory that is gone", func(t *testing.T) {
		wd := filepath.Join(t.TempDir(), "gone")
		if err := os.Mkdir(wd, 0o700); err != nil {
			t.Fatal(err)
		}

		t.Chdir(wd)

		if err := os.Remove(wd); err != nil {
			t.Fatal(err)
		}

		if err := makeStateDirAs("state", 0, ownerOf); err == nil {
			t.Error("error = nil, want the working directory's")
		}
	})
}
