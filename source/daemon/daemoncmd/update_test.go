package daemoncmd_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/daemon/daemoncmd"
	"go.vipengele.org/daemon/selfupdate"
	"go.vipengele.org/daemon/service"
	"go.vipengele.org/update"
	"go.vipengele.org/update/updatetest"
)

// The tests that run the update command never call t.Parallel: the command runs the staged
// release binary, and a process forked by another test inherits every descriptor open at that
// moment until it execs, so an executable some parallel test still holds open for writing fails
// the exec with ETXTBSY.

const (
	updateName  = "atk"
	updateOwner = "pedromvgomes"
	updateRepo  = "agentic-toolkit"
	fromVersion = "v1.0.0"
	toVersion   = "v1.1.0"
	stays       = "stays down once it exits"
)

// updateFixture is an executable holding "old" in its own resolved directory, an updatetest
// server publishing release toVersion of it, a Config running fromVersion whose executable is
// that file and whose requests go to the server, and a Machine over a file store.
type updateFixture struct {
	exe     string
	srv     *updatetest.Server
	cfg     update.Config
	store   *selfupdate.FileStore
	machine *selfupdate.Machine
	clock   *clocktest.Manual
}

func newUpdateFixture(t *testing.T) updateFixture {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	exe := filepath.Join(dir, updateName)
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	rel := updatetest.NewRelease(t, updateOwner, updateRepo, toVersion, updateName)
	srv := updatetest.NewServer(t, rel)
	home := t.TempDir()

	cfg := update.Config{
		Identity: spec.Identity{
			Name:      updateName,
			Owner:     updateOwner,
			Repo:      updateRepo,
			EnvPrefix: "ATK",
			DirName:   updateRepo,
		},
		Version:     fromVersion,
		TrustedKeys: []string{srv.PublicKey()},
		TempDir:     t.TempDir(),
		StateDir:    t.TempDir(),
		HTTPClient:  srv.Client(),
		Executable:  func() (string, error) { return exe, nil },
		InContainer: func() bool { return false },
		Getenv:      func(string) string { return "" },
		UserHomeDir: func() (string, error) { return home, nil },
		Source: &update.GitHubSource{
			Owner:      updateOwner,
			Repo:       updateRepo,
			HTTPClient: srv.Client(),
			WebURL:     srv.WebURL(),
			APIURL:     srv.APIURL(),
		},
	}

	store := selfupdate.NewFileStore(filepath.Join(t.TempDir(), "update.json"))
	m, err := selfupdate.New(store, fromVersion)
	if err != nil {
		t.Fatalf("selfupdate.New: %v", err)
	}

	return updateFixture{
		exe:     exe,
		srv:     srv,
		cfg:     cfg,
		store:   store,
		machine: m,
		clock:   clocktest.New(time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)),
	}
}

// config is the UpdateConfig of f acting on mgr for a service running f's executable.
func (f updateFixture) config(mgr daemoncmd.ManagerFunc) daemoncmd.UpdateConfig {
	return daemoncmd.UpdateConfig{
		Update:        f.cfg,
		Machine:       f.machine,
		Manager:       mgr,
		ServiceBinary: f.exe,
		Clock:         f.clock,
	}
}

// downloads returns how many requests the server has received for the release's assets.
func (f updateFixture) downloads() int {
	return f.srv.Requests(updatetest.TargetArchive) + f.srv.Requests(updatetest.TargetChecksums) +
		f.srv.Requests(updatetest.TargetSignature)
}

// assertInstalled fails t unless the executable holds the release of toVersion.
func (f updateFixture) assertInstalled(t *testing.T) {
	t.Helper()
	got, err := os.ReadFile(f.exe)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(got, updatetest.ReleaseExecutable(t, toVersion)) {
		t.Errorf("executable holds %q, want the release of %s", got, toVersion)
	}
}

// assertOld fails t unless the file at path holds the previous binary.
func assertOld(t *testing.T, path string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "old" {
		t.Errorf("%s holds %q, want %q", path, got, "old")
	}
}

// sequenceManager is a fakeManager whose Status returns states in turn, repeating the last one.
type sequenceManager struct {
	*fakeManager
	states []service.State
}

func (s *sequenceManager) Status(context.Context) (service.Status, error) {
	st := service.Status{State: s.states[0]}
	if len(s.states) > 1 {
		s.states = s.states[1:]
	}
	return st, s.call("Status")
}

// managerFunc returns a ManagerFunc that records its call and returns s.
func (s *sequenceManager) managerFunc() daemoncmd.ManagerFunc {
	return func(context.Context, *spec.Invocation) (service.Manager, error) {
		return s, s.call("manager")
	}
}

// newSequence returns a sequenceManager reporting states in turn, failing the methods errs names.
func newSequence(errs map[string]error, states ...service.State) *sequenceManager {
	return &sequenceManager{fakeManager: &fakeManager{errs: errs}, states: states}
}

// result is what one run of the update command wrote and returned.
type result struct {
	stdout, stderr string
	err            error
}

// build returns the Machine of the build of version over f's record.
func (f updateFixture) build(t *testing.T, version string) *selfupdate.Machine {
	t.Helper()
	m, err := selfupdate.New(f.store, version)
	if err != nil {
		t.Fatalf("selfupdate.New: %v", err)
	}
	return m
}

// confirm returns a function that confirms the update as a service that may not remove its backup
// does.
func (f updateFixture) confirm(t *testing.T) func() {
	t.Helper()
	return f.record(t, func(rec *selfupdate.Record) { rec.Status = selfupdate.StatusConfirmed })
}

// record returns a function that applies change to f's record, standing for the service.
func (f updateFixture) record(t *testing.T, change func(*selfupdate.Record)) func() {
	t.Helper()
	return func() {
		err := f.store.Update(t.Context(), func(rec selfupdate.Record) (selfupdate.Record, error) {
			change(&rec)
			return rec, nil
		})
		if err != nil {
			t.Errorf("Update: %v", err)
		}
	}
}

// runUpdate runs the update command of cfg with --yes, advancing clock by the poll interval
// whenever the command waits on it, until the command returns. A wait holds two timers, the poll and
// the time limit; a step of the command holds the time limit alone.
func runUpdate(t *testing.T, cfg daemoncmd.UpdateConfig, clock *clocktest.Manual) result {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan result, 1)
	go func() {
		defer cancel()
		stdout, stderr, err := runOutput(t, daemoncmd.NewUpdate(cfg)[0], spec.OutputOptions{}, map[string]any{"yes": true})
		done <- result{stdout: stdout, stderr: stderr, err: err}
	}()

	for awaitTimers(ctx, clock, 2) == nil {
		clock.Advance(500 * time.Millisecond)
	}
	return <-done
}

// assertContains fails t unless s holds every one of want.
func assertContains(t *testing.T, what, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Errorf("%s = %q, want it to contain %q", what, s, w)
		}
	}
}

// assertCalls fails t unless the manager's calls are want.
func assertCalls(t *testing.T, f *fakeManager, want ...string) {
	t.Helper()
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
}

// assertPending fails t unless the record is the pending update of f's executable.
func assertPending(t *testing.T, f updateFixture) {
	t.Helper()
	rec, err := f.machine.State(t.Context())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if rec.Status != selfupdate.StatusPending || rec.FromVersion != fromVersion || rec.ToVersion != toVersion ||
		rec.Target != f.exe || rec.Backup != f.exe+".old" {
		t.Errorf("record = %+v, want pending %s → %s of %s", rec, fromVersion, toVersion, f.exe)
	}
}

// assertRestored fails t unless the previous binary is back and the record of the update is rolled
// back with one failed round and a reason that holds reason.
func assertRestored(t *testing.T, f updateFixture, reason string) {
	t.Helper()
	assertOld(t, f.exe)
	if _, err := os.Lstat(f.exe + ".old"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Lstat of the backup = %v, want none", err)
	}
	rec, err := f.machine.State(t.Context())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if rec.Status != selfupdate.StatusRolledBack || rec.FailedRounds != 1 || !strings.Contains(rec.Reason, reason) {
		t.Errorf("record = %+v, want rolled back with one failed round for %q", rec, reason)
	}
}

func TestNewUpdateReturnsValidCommands(t *testing.T) {
	f := newUpdateFixture(t)
	cmds := daemoncmd.NewUpdate(f.config(newSequence(nil, service.StateRunning).managerFunc()))
	var names []string
	for _, cmd := range cmds {
		if err := cmd.Validate(); err != nil {
			t.Errorf("Validate %s: %v", cmd.Name, err)
		}
		if _, ok := cmd.Annotations[spec.SkipUpdateCheck]; !ok {
			t.Errorf("%s runs the update check, want it exempt", cmd.Name)
		}
		names = append(names, cmd.Name)
	}
	if want := []string{"update", "update-rollback"}; !slices.Equal(names, want) {
		t.Errorf("commands = %v, want %v", names, want)
	}
}

func TestNewUpdatePanicsWithoutAMachineOrAManager(t *testing.T) {
	f := newUpdateFixture(t)
	for name, cfg := range map[string]daemoncmd.UpdateConfig{
		"Machine": {Manager: newSequence(nil, service.StateRunning).managerFunc()},
		"Manager": {Machine: f.machine},
	} {
		func() {
			defer func() {
				r := recover()
				if msg, _ := r.(string); !strings.Contains(msg, name+" is nil") {
					t.Errorf("panic = %v, want one naming %s", r, name)
				}
			}()
			daemoncmd.NewUpdate(cfg)
		}()
	}
}

func TestUpdateSucceedsOnceTheServiceConfirms(t *testing.T) {
	for name, removed := range map[string]bool{"backup left": false, "backup removed by the service": true} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			mgr := newSequence(nil, service.StateRunning)
			mgr.on = map[string]func(){"Restart": func() {
				f.confirm(t)()
				if removed {
					if err := os.Remove(f.exe + ".old"); err != nil {
						t.Errorf("Remove: %v", err)
					}
				}
			}}

			r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
			if r.err != nil {
				t.Fatalf("Run error = %v, want nil", r.err)
			}
			assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart")
			assertContains(t, "stderr", r.stderr, "restarted and runs "+toVersion, "updated "+updateName)
			if strings.Contains(r.stderr, "is left at") {
				t.Errorf("stderr = %q, want nothing about a backup left", r.stderr)
			}
			f.assertInstalled(t)
			if _, err := os.Lstat(f.exe + ".old"); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Lstat of the backup = %v, want none", err)
			}
		})
	}
}

func TestUpdateWarnsWhenItCannotRemoveTheBackupOfAConfirmedUpdate(t *testing.T) {
	f := newUpdateFixture(t)
	backup := f.exe + ".old"
	mgr := newSequence(nil, service.StateRunning)
	mgr.on = map[string]func(){"Restart": func() {
		// A directory that is not empty is a backup nobody can remove as a file.
		if err := errors.Join(os.Remove(backup), os.MkdirAll(filepath.Join(backup, "in"), 0o755)); err != nil {
			t.Errorf("replace the backup: %v", err)
		}
		f.confirm(t)()
	}}

	r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
	if r.err != nil {
		t.Fatalf("Run error = %v, want nil", r.err)
	}
	assertContains(t, "stderr", r.stderr, "the previous binary is left at "+backup, "updated "+updateName)
}

func TestUpdateFailsWhenTheServiceRollsBackByItself(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := newSequence(nil, service.StateRunning)
	mgr.on = map[string]func(){"Restart": func() {
		if ok, err := f.build(t, toVersion).MarkFailed(t.Context(), "no \x1b[31mmigration"); !ok || err != nil {
			t.Errorf("MarkFailed = %v, %v, want true and nil", ok, err)
		}
	}}

	r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
	if r.err == nil {
		t.Fatal("Run error = nil, want one")
	}
	assertContains(t, "error", r.err.Error(), toVersion+" does not work", "the service has put the previous version back",
		`no \x1b[31mmigration`)
	if strings.Contains(r.stderr, "updated "+updateName) {
		t.Errorf("stderr = %q, want no success line", r.stderr)
	}
	assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart")
	assertRestored(t, f, "migration")
}

func TestUpdateRestoresForAServiceThatAsksForIt(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := newSequence(nil, service.StateRunning)
	mgr.on = map[string]func(){"Restart": f.record(t, func(rec *selfupdate.Record) {
		rec.RestoreNeeded, rec.Reason = true, "boot attempt 4"
		// The record belongs to the service's account: the paths in it move nothing.
		rec.Target, rec.Backup = filepath.Join(t.TempDir(), "target"), filepath.Join(t.TempDir(), "backup")
	})}

	start := f.clock.Now()
	r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
	if r.err == nil {
		t.Fatal("Run error = nil, want one")
	}
	assertContains(t, "error", r.err.Error(), toVersion+" does not work, and the previous version is back", "boot attempt 4")
	if waited := f.clock.Now().Sub(start); waited != 0 {
		t.Errorf("waited %s, want no wait", waited)
	}
	assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart", "Stop", "Start")
	assertRestored(t, f, "boot attempt 4")
}

func TestUpdateRestoresWhenTheServiceDoesNotRunAtTheTimeLimit(t *testing.T) {
	for _, state := range []service.State{service.StateFailed, service.StateStarting, service.StateStopped} {
		t.Run(state.String(), func(t *testing.T) {
			f := newUpdateFixture(t)
			// systemctl reports the first failed start of a notifying service as a failed restart.
			mgr := newSequence(map[string]error{"Restart": errors.New("systemctl: exit 1")}, service.StateRunning, state)

			start := f.clock.Now()
			r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
			if r.err == nil {
				t.Fatal("Run error = nil, want one")
			}
			want := "the service is " + state.String() + " 2m0s after the restart"
			assertContains(t, "error", r.err.Error(), toVersion+" does not work, and the previous version is back",
				want+", which failed: systemctl: exit 1")
			if waited := f.clock.Now().Sub(start); waited != 2*time.Minute {
				t.Errorf("waited %s, want 2m", waited)
			}
			assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart", "Status", "Stop", "Start")
			assertRestored(t, f, want)
			if rec, err := f.machine.State(t.Context()); err != nil || strings.Contains(rec.Reason, "systemctl") {
				t.Errorf("record = %+v, %v, want a reason without the error of the service manager", rec, err)
			}
		})
	}
}

func TestUpdateLeavesAnUnconfirmedUpdatePending(t *testing.T) {
	restartErr := errors.New("systemctl: exit 1")
	tests := map[string]struct {
		restart error
		state   service.State
		want    string
		fails   bool
	}{
		"waiting":        {state: service.StateRunning, want: "the service runs but has not confirmed the update 1s after the restart"},
		"restart failed": {restart: restartErr, state: service.StateRunning, want: "restarting the service failed: systemctl: exit 1", fails: true},
		"unknown":        {state: service.StateUnknown, want: "the state of the service is unknown", fails: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			mgr := newSequence(map[string]error{"Restart": tc.restart}, service.StateRunning, tc.state)
			cfg := f.config(mgr.managerFunc())
			cfg.ConfirmTimeout = time.Second

			r := runUpdate(t, cfg, f.clock)
			said := r.stderr
			if tc.fails {
				if r.err == nil {
					t.Fatal("Run error = nil, want one")
				}
				said = r.err.Error()
			} else if r.err != nil {
				t.Fatalf("Run error = %v, want nil", r.err)
			}
			if tc.restart != nil && !errors.Is(r.err, tc.restart) {
				t.Errorf("Run error = %v, want one matching the restart's", r.err)
			}
			assertContains(t, "message", said, toVersion+" is installed", tc.want, "stays pending", f.exe+".old", "update-rollback")
			assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart", "Status")
			f.assertInstalled(t)
			assertOld(t, f.exe+".old")
			assertPending(t, f)
		})
	}
}

// stuckManager is a sequenceManager whose Restart, or Status after it, returns only once its context is
// done, after letting the time limit pass.
type stuckManager struct {
	*sequenceManager
	method string
	elapse func()
	// restart is the context of the last Restart.
	restart context.Context
}

func (m *stuckManager) Restart(ctx context.Context) error {
	m.restart = ctx
	return errors.Join(m.sequenceManager.Restart(ctx), m.hang(ctx, "Restart"))
}

func (m *stuckManager) Status(ctx context.Context) (service.Status, error) {
	st, err := m.sequenceManager.Status(ctx)
	if slices.Contains(m.calls, "Restart") {
		err = errors.Join(err, m.hang(ctx, "Status"))
	}
	return st, err
}

func (m *stuckManager) hang(ctx context.Context, method string) error {
	if m.method != method {
		return nil
	}
	m.elapse()
	<-ctx.Done()
	return ctx.Err()
}

// loadStore is a Store whose Load goes through load.
type loadStore struct {
	selfupdate.Store
	load func(rec selfupdate.Record, err error) (selfupdate.Record, error)
}

func (s loadStore) Load(ctx context.Context) (selfupdate.Record, error) {
	return s.load(s.Store.Load(ctx))
}

func TestUpdateReadsTheRecordOnceMoreAtTheTimeLimit(t *testing.T) {
	errRead := errors.New("read: input/output error")
	tests := map[string]struct {
		readErr error
		want    string
	}{
		"confirmed since the last poll": {},
		"unreadable":                    {readErr: errRead, want: "its record cannot be read: selfupdate: state: read: input/output error"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			mgr := newSequence(nil, service.StateRunning)
			settle := sync.OnceFunc(func() {
				f.record(t, func(rec *selfupdate.Record) { rec.Status = selfupdate.StatusConfirmed })()
				f.clock.Advance(time.Second)
			})
			m, err := selfupdate.New(loadStore{Store: f.store, load: func(rec selfupdate.Record, err error) (selfupdate.Record, error) {
				if !slices.Contains(mgr.calls, "Restart") {
					return rec, err
				}
				settle()
				if tc.readErr != nil {
					return selfupdate.Record{}, tc.readErr
				}
				return rec, err
			}}, fromVersion)
			if err != nil {
				t.Fatalf("selfupdate.New: %v", err)
			}
			cfg := f.config(mgr.managerFunc())
			cfg.Machine, cfg.ConfirmTimeout = m, time.Second

			r := runUpdate(t, cfg, f.clock)
			if !errors.Is(r.err, tc.readErr) {
				t.Fatalf("Run error = %v, want one matching %v", r.err, tc.readErr)
			}
			if tc.want != "" {
				assertContains(t, "error", r.err.Error(), tc.want)
			}
			if strings.Contains(r.stderr, "has not confirmed the update") {
				t.Errorf("stderr = %q, want no word of a missing confirmation", r.stderr)
			}
		})
	}
}

func TestAServiceManagerThatDoesNotAnswerHangsNoUpdate(t *testing.T) {
	for method, want := range map[string]string{
		"Restart": "restarting the service failed: gave up after 1s",
		"Status":  "the state of the service is unknown (gave up after 1s",
	} {
		t.Run(method, func(t *testing.T) {
			f := newUpdateFixture(t)
			mgr := &stuckManager{
				sequenceManager: newSequence(nil, service.StateRunning),
				method:          method,
				elapse:          func() { f.clock.Advance(time.Second) },
			}
			cfg := f.config(func(context.Context, *spec.Invocation) (service.Manager, error) { return mgr, nil })
			cfg.ConfirmTimeout = time.Second

			r := runUpdate(t, cfg, f.clock)
			if !errors.Is(r.err, context.Canceled) {
				t.Fatalf("Run error = %v, want one matching context.Canceled", r.err)
			}
			assertContains(t, "error", r.err.Error(), want, "stays pending")
			assertNotOnlyCancelled(t, r.err)
			assertPending(t, f)
		})
	}
}

func TestTheContextOfAStepEndsWithIt(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := &stuckManager{sequenceManager: newSequence(nil, service.StateRunning)}
	mgr.on = map[string]func(){"Restart": f.record(t, func(rec *selfupdate.Record) { rec.Status = selfupdate.StatusConfirmed })}
	cfg := f.config(func(context.Context, *spec.Invocation) (service.Manager, error) { return mgr, nil })

	if r := runUpdate(t, cfg, f.clock); r.err != nil {
		t.Fatalf("Run error = %v, want nil", r.err)
	}
	if mgr.restart.Err() == nil {
		t.Error("the context of the restart outlives it")
	}
}

func TestUpdateFailsAtOnceWithoutThePrivilegesToRestart(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := newSequence(map[string]error{"Restart": service.ErrPrivilegesRequired}, service.StateRunning)

	r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
	if !errors.Is(r.err, service.ErrPrivilegesRequired) {
		t.Fatalf("Run error = %v, want one matching service.ErrPrivilegesRequired", r.err)
	}
	assertContains(t, "error", r.err.Error(), "the service was not restarted", "update-rollback")
	assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart")
	f.assertInstalled(t)
	assertPending(t, f)
}

// onlyCancelled reports whether every leaf of err is context.Canceled: an app writes nothing for an
// interrupted command that returns such an error.
func onlyCancelled(err error) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if joined, ok := e.(interface{ Unwrap() []error }); ok {
			return !slices.ContainsFunc(joined.Unwrap(), func(err error) bool { return !onlyCancelled(err) })
		}
	}
	return errors.Is(err, context.Canceled)
}

func assertNotOnlyCancelled(t *testing.T, err error) {
	t.Helper()
	if onlyCancelled(err) {
		t.Errorf("error = %v, want it to hold more than a cancellation", err)
	}
}

func TestUpdateLeavesTheUpdatePendingWhenTheWaitIsInterrupted(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := newSequence(nil, service.StateRunning, service.StateFailed)
	cmds := daemoncmd.NewUpdate(f.config(mgr.managerFunc()))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	inv := spec.NewInvocation(&spec.Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}, nil, map[string]any{"yes": true})
	inv.Output = spec.NewOutput(spec.OutputOptions{NoColorStdout: true, NoColorStderr: true})
	done := make(chan error, 1)
	go func() { done <- cmds[0].Run(ctx, inv) }()

	if err := awaitTimers(t.Context(), f.clock, 2); err != nil {
		t.Fatalf("awaitTimers: %v", err)
	}
	cancel()

	err := <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want one matching context.Canceled", err)
	}
	assertContains(t, "error", err.Error(), toVersion+" is installed", "interrupted", "stays pending", "update-rollback")
	assertNotOnlyCancelled(t, err)
	assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart")
	if n := f.clock.Pending(); n != 0 {
		t.Errorf("%d timers pending after the command, want none", n)
	}
	f.assertInstalled(t)
	assertPending(t, f)
}

func TestUpdateReportsWhatTheServiceSettledBeforeItStopped(t *testing.T) {
	tests := map[string]struct {
		settle func(*selfupdate.Record)
		want   string
	}{
		"confirmed":               {settle: func(rec *selfupdate.Record) { rec.Status = selfupdate.StatusConfirmed }},
		"recorded as rolled back": {settle: func(rec *selfupdate.Record) { rec.Status = selfupdate.StatusRolledBack }, want: "but " + toVersion + " is still installed"},
		"forgotten":               {settle: func(rec *selfupdate.Record) { *rec = selfupdate.Record{} }, want: "no longer says what became of it"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			mgr := newSequence(nil, service.StateRunning, service.StateStarting)
			mgr.on = map[string]func(){"Stop": f.record(t, tc.settle)}
			cfg := f.config(mgr.managerFunc())
			cfg.ConfirmTimeout = time.Second

			r := runUpdate(t, cfg, f.clock)
			if tc.want == "" && r.err != nil {
				t.Errorf("Run error = %v, want nil", r.err)
			}
			if tc.want != "" && (r.err == nil || !strings.Contains(r.err.Error(), tc.want)) {
				t.Errorf("Run error = %v, want one holding %q", r.err, tc.want)
			}
			assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart", "Status", "Stop", "Start")
			f.assertInstalled(t)
		})
	}
}

// failsUpdateAfter is a store whose Update fails with errStore once the update of its number has run
// its function, and passes every other one on.
type failsUpdateAfter struct {
	selfupdate.Store
	updates int
}

func (s *failsUpdateAfter) Update(ctx context.Context, fn func(selfupdate.Record) (selfupdate.Record, error)) error {
	s.updates--
	if s.updates != 0 {
		return s.Store.Update(ctx, fn)
	}
	rec, err := s.Load(ctx)
	if err == nil {
		_, err = fn(rec)
	}
	return errors.Join(err, errStore)
}

func TestUpdateThatFailsToRecordTheRollbackLeavesItToTheNextBoot(t *testing.T) {
	f := newUpdateFixture(t)
	m, err := selfupdate.New(&failsUpdateAfter{Store: f.store, updates: 2}, fromVersion)
	if err != nil {
		t.Fatalf("selfupdate.New: %v", err)
	}
	mgr := newSequence(nil, service.StateRunning, service.StateFailed)
	mgr.on = map[string]func(){"Start": func() {
		if rolledBack, err := f.build(t, fromVersion).Boot(t.Context()); rolledBack || err != nil {
			t.Errorf("Boot of the previous build = %v, %v, want false and nil", rolledBack, err)
		}
	}}
	cfg := f.config(mgr.managerFunc())
	cfg.Machine, cfg.ConfirmTimeout = m, time.Second

	r := runUpdate(t, cfg, f.clock)
	if !errors.Is(r.err, errStore) {
		t.Fatalf("Run error = %v, want one matching the store's", r.err)
	}
	assertContains(t, "error", r.err.Error(), "the previous binary is back at "+f.exe, "its next start records the rollback")
	assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart", "Status", "Stop", "Start")
	assertRestored(t, f, "its rollback was not recorded")
}

func TestUpdateNamesTheFilesWhenItCannotRestore(t *testing.T) {
	errStop, errStart := errors.New("stop: exit 1"), errors.New("start: exit 1")
	tests := map[string]struct {
		errs   map[string]error
		on     func(f updateFixture) map[string]func()
		wantIs []error
		want   func(exe string) []string
		calls  []string
	}{
		"stop fails": {
			errs:   map[string]error{"Stop": errStop},
			wantIs: []error{errStop},
			want: func(exe string) []string {
				return []string{"kept at " + exe + ".old", "move that file to " + exe + " "}
			},
			calls: []string{"manager", "Status", "Restart", "Status", "Stop", "Start"},
		},
		"no backup, and the start fails": {
			errs: map[string]error{"Start": errStart},
			on: func(f updateFixture) map[string]func() {
				return map[string]func(){"Stop": func() { _ = os.Remove(f.exe + ".old") }}
			},
			wantIs: []error{errStart},
			want: func(exe string) []string {
				return []string{"the binary at " + exe + " may already be the previous one"}
			},
			calls: []string{"manager", "Status", "Restart", "Status", "Stop", "Start"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			mgr := newSequence(tc.errs, service.StateRunning, service.StateFailed)
			if tc.on != nil {
				mgr.on = tc.on(f)
			}
			cfg := f.config(mgr.managerFunc())
			cfg.ConfirmTimeout = time.Second

			r := runUpdate(t, cfg, f.clock)
			for _, want := range tc.wantIs {
				if !errors.Is(r.err, want) {
					t.Fatalf("Run error = %v, want one matching %v", r.err, want)
				}
			}
			assertContains(t, "error", r.err.Error(), append(tc.want(f.exe), toVersion+" does not work")...)
			assertCalls(t, mgr.fakeManager, tc.calls...)
			f.assertInstalled(t)
			assertPending(t, f)
		})
	}
}

func TestAFailedStartSaysWhatBecameOfTheUpdate(t *testing.T) {
	tests := map[string]struct {
		settle func(*selfupdate.Record)
		want   string
		not    string
	}{
		"restored":  {settle: func(*selfupdate.Record) {}, want: "the previous binary is back at ", not: "kept at"},
		"confirmed": {settle: func(rec *selfupdate.Record) { rec.Status = selfupdate.StatusConfirmed }, want: `recorded as "confirmed"`, not: "does not work"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			errStart := errors.New("start: exit 1")
			f := newUpdateFixture(t)
			mgr := newSequence(map[string]error{"Start": errStart}, service.StateRunning, service.StateFailed)
			mgr.on = map[string]func(){"Stop": f.record(t, tc.settle)}
			cfg := f.config(mgr.managerFunc())
			cfg.ConfirmTimeout = time.Second

			r := runUpdate(t, cfg, f.clock)
			if !errors.Is(r.err, errStart) {
				t.Fatalf("Run error = %v, want one matching the start's", r.err)
			}
			assertContains(t, "error", r.err.Error(), tc.want, "starting the service failed: start: exit 1")
			if strings.Contains(r.err.Error(), tc.not) {
				t.Errorf("error = %q, want it without %q", r.err, tc.not)
			}
			if strings.Contains(r.stderr, "is restarted and runs") {
				t.Errorf("stderr = %q, which says a service that did not start runs", r.stderr)
			}
		})
	}
}

// stuckStore is a Store that answers only once its context is done while stuck says so, as over a
// record its owner has replaced with a pipe. It first runs elapse, which lets the time limit pass.
type stuckStore struct {
	selfupdate.Store
	stuck  func() bool
	elapse func()
}

func (s stuckStore) Load(ctx context.Context) (selfupdate.Record, error) {
	if s.stuck() {
		s.elapse()
		<-ctx.Done()
		return selfupdate.Record{}, ctx.Err()
	}
	return s.Store.Load(ctx)
}

func (s stuckStore) Update(ctx context.Context, fn func(selfupdate.Record) (selfupdate.Record, error)) error {
	if s.stuck() {
		s.elapse()
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Store.Update(ctx, fn)
}

// lateStore is a Store whose first Update after the install stores the record and then reports that its
// time ran out, as a FileStore does when its write outlasts the context.
type lateStore struct {
	selfupdate.Store
	late func() bool
}

func (s lateStore) Update(ctx context.Context, fn func(selfupdate.Record) (selfupdate.Record, error)) error {
	late := s.late()
	err := s.Store.Update(ctx, fn)
	if err == nil && late {
		return context.Canceled
	}
	return err
}

func TestARecordStoredTooLateIsSettled(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := newSequence(nil, service.StateRunning)
	updates := 0
	m, err := selfupdate.New(lateStore{Store: f.store, late: func() bool {
		updates++
		return updates == 1
	}}, fromVersion)
	if err != nil {
		t.Fatalf("selfupdate.New: %v", err)
	}
	cfg := f.config(mgr.managerFunc())
	cfg.Machine = m

	r := runUpdate(t, cfg, f.clock)
	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("Run error = %v, want one matching context.Canceled", r.err)
	}
	if strings.Contains(r.err.Error(), "settling its record failed") {
		t.Errorf("error = %q, want no word of a record that was settled", r.err)
	}
	assertOld(t, f.exe)
	if rec, err := f.machine.State(t.Context()); err != nil || rec.Status != selfupdate.StatusRolledBack || rec.FailedRounds != 0 {
		t.Errorf("record = %+v, %v, want it rolled back with no failed round", rec, err)
	}
	assertCalls(t, mgr.fakeManager)
}

func TestARecordThatCannotBeReadHangsNoCommand(t *testing.T) {
	update := func(t *testing.T, f updateFixture, cfg daemoncmd.UpdateConfig) result {
		t.Helper()
		return runUpdate(t, cfg, f.clock)
	}
	installed := false
	tests := map[string]struct {
		run   func(*testing.T, updateFixture, daemoncmd.UpdateConfig) result
		stuck func(f updateFixture, calls []string) bool
		want  string
		calls []string
	}{
		"guarding the backup": {
			run:   update,
			stuck: func(updateFixture, []string) bool { return true },
			want:  "whether the backup is in use: gave up after 1s",
		},
		"recording the update": {
			run: update,
			// Before the install it is the guard of the backup that reads the record.
			stuck: func(f updateFixture, _ []string) bool {
				_, err := os.Lstat(f.exe + ".old")
				installed = installed || err == nil
				return installed
			},
			want: "settling its record failed too, and until the service next starts the record may refuse another update: gave up after 1s",
		},
		"following it": {
			run:   update,
			stuck: func(_ updateFixture, calls []string) bool { return slices.Contains(calls, "Restart") },
			want:  "putting the previous binary back failed: gave up after 1s",
			calls: []string{"manager", "Status", "Restart", "Status", "Stop", "Start"},
		},
		"update-rollback": {
			run: func(t *testing.T, _ updateFixture, cfg daemoncmd.UpdateConfig) result {
				t.Helper()
				return runRollback(t, cfg)
			},
			stuck: func(updateFixture, []string) bool { return true },
			want:  "gave up after 1s",
			calls: []string{"manager", "CheckPrivileges"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			mgr := newSequence(nil, service.StateRunning, service.StateFailed)
			m, err := selfupdate.New(stuckStore{
				Store:  f.store,
				stuck:  func() bool { return tc.stuck(f, mgr.calls) },
				elapse: func() { f.clock.Advance(time.Second) },
			}, fromVersion)
			if err != nil {
				t.Fatalf("selfupdate.New: %v", err)
			}
			cfg := f.config(mgr.managerFunc())
			cfg.Machine, cfg.ConfirmTimeout = m, time.Second

			r := tc.run(t, f, cfg)
			if r.err == nil {
				t.Fatal("Run error = nil, want one")
			}
			assertContains(t, "error", r.err.Error(), tc.want)
			assertNotOnlyCancelled(t, r.err)
			assertCalls(t, mgr.fakeManager, tc.calls...)
		})
	}
}

// beginUpdate installs a pending update in f, as update leaves it for a service that has not
// confirmed.
func beginUpdate(t *testing.T, f updateFixture) {
	t.Helper()
	err := errors.Join(
		os.Rename(f.exe, f.exe+".old"),
		os.WriteFile(f.exe, updatetest.ReleaseExecutable(t, toVersion), 0o755),
		f.machine.Begin(t.Context(), selfupdate.Pending{
			FromVersion: fromVersion, ToVersion: toVersion, Target: f.exe, Backup: f.exe + ".old",
		}),
	)
	if err != nil {
		t.Fatalf("begin an update: %v", err)
	}
}

// runRollback runs the update-rollback command of cfg.
func runRollback(t *testing.T, cfg daemoncmd.UpdateConfig) result {
	t.Helper()
	stdout, stderr, err := runOutput(t, daemoncmd.NewUpdate(cfg)[1], spec.OutputOptions{}, nil)
	return result{stdout: stdout, stderr: stderr, err: err}
}

func TestUpdateRollbackPutsThePreviousBinaryBack(t *testing.T) {
	for name, version := range map[string]string{"previous build": fromVersion, "new build": toVersion} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			beginUpdate(t, f)
			mgr := newSequence(nil, service.StateRunning)
			cfg := f.config(mgr.managerFunc())
			cfg.Machine = f.build(t, version)
			cfg.ConfirmTimeout = time.Minute

			r := runRollback(t, cfg)
			if r.err != nil {
				t.Fatalf("Run error = %v, want nil", r.err)
			}
			assertContains(t, "stderr", r.stderr, "the previous binary is back at "+f.exe)
			assertCalls(t, mgr.fakeManager, "manager", "CheckPrivileges", "Stop", "Start")
			assertRestored(t, f, "by an operator with update-rollback")
		})
	}
}

func TestUpdateRollbackRefuses(t *testing.T) {
	tests := map[string]struct {
		change func(t *testing.T, f updateFixture)
		errs   map[string]error
		is     error
		want   string
		calls  []string
	}{
		"no update pending": {
			change: func(t *testing.T, f updateFixture) { f.confirm(t)() },
			is:     selfupdate.ErrNoPendingUpdate,
			calls:  []string{"manager", "CheckPrivileges"},
		},
		"another target": {
			change: func(t *testing.T, f updateFixture) {
				f.record(t, func(rec *selfupdate.Record) { rec.Target = "/etc/passwd" })()
			},
			want:  `the record names "/etc/passwd"`,
			calls: []string{"manager", "CheckPrivileges"},
		},
		"another backup": {
			change: func(t *testing.T, f updateFixture) {
				f.record(t, func(rec *selfupdate.Record) { rec.Backup = "/tmp/evil" })()
			},
			want:  `the backup "/tmp/evil"`,
			calls: []string{"manager", "CheckPrivileges"},
		},
		"no privileges": {
			errs:  map[string]error{"CheckPrivileges": service.ErrPrivilegesRequired},
			is:    service.ErrPrivilegesRequired,
			calls: []string{"manager", "CheckPrivileges"},
		},
		"service not installed": {
			errs:  map[string]error{"Stop": service.ErrNotInstalled},
			is:    service.ErrNotInstalled,
			want:  "check that the service runs",
			calls: []string{"manager", "CheckPrivileges", "Stop", "Start"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			beginUpdate(t, f)
			if tc.change != nil {
				tc.change(t, f)
			}
			mgr := newSequence(tc.errs, service.StateRunning)

			r := runRollback(t, f.config(mgr.managerFunc()))
			if r.err == nil || tc.is != nil && !errors.Is(r.err, tc.is) {
				t.Fatalf("Run error = %v, want one matching %v", r.err, tc.is)
			}
			assertContains(t, "error", r.err.Error(), tc.want)
			assertCalls(t, mgr.fakeManager, tc.calls...)
			f.assertInstalled(t)
			assertOld(t, f.exe+".old")
		})
	}
}

func TestUpdateRollbackSaysWhenTheServiceSettlesTheUpdateFirst(t *testing.T) {
	f := newUpdateFixture(t)
	beginUpdate(t, f)
	mgr := newSequence(nil, service.StateRunning)
	mgr.on = map[string]func(){"Stop": f.confirm(t)}

	r := runRollback(t, f.config(mgr.managerFunc()))
	if !errors.Is(r.err, selfupdate.ErrNoPendingUpdate) {
		t.Fatalf("Run error = %v, want one matching selfupdate.ErrNoPendingUpdate", r.err)
	}
	assertCalls(t, mgr.fakeManager, "manager", "CheckPrivileges", "Stop", "Start")
	f.assertInstalled(t)
}

func TestUpdateLeavesAServiceThatDoesNotRunAlone(t *testing.T) {
	tests := map[string]struct {
		state service.State
		want  string
	}{
		"stopped":  {state: service.StateStopped, want: "runs " + toVersion + " when next started"},
		"starting": {state: service.StateStarting, want: "the next launch runs the new binary"},
		"failed":   {state: service.StateFailed, want: "the service is failed; start it by hand"},
		"unknown":  {state: service.StateUnknown, want: "state of the service is unknown; restart it yourself"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			mgr := newSequence(nil, tc.state)

			r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
			if r.err != nil {
				t.Fatalf("Run error = %v, want nil", r.err)
			}
			assertCalls(t, mgr.fakeManager, "manager", "Status")
			assertContains(t, "stderr", r.stderr, tc.want, "updated "+updateName)
			f.assertInstalled(t)
			assertPending(t, f)
		})
	}
}

func TestUpdateWarnsWhenTheStatusCannotBeRead(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := newSequence(map[string]error{"Status": service.ErrManagerUnreachable}, service.StateUnknown)

	r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
	if r.err != nil {
		t.Fatalf("Run error = %v, want nil", r.err)
	}
	assertCalls(t, mgr.fakeManager, "manager", "Status")
	assertContains(t, "stderr", r.stderr, "unknown ("+service.ErrManagerUnreachable.Error()+")")
}

func TestUpdateSaysNothingRestartsAnUnmanagedBinary(t *testing.T) {
	tests := map[string]struct {
		mgr    daemoncmd.ManagerFunc
		binary string
	}{
		"not installed": {mgr: newSequence(nil, service.StateNotInstalled).managerFunc()},
		"manager says not installed": {
			mgr: failing(service.ErrNotInstalled),
		},
		"container": {mgr: failing(&service.ContainerError{Instead: "restart the container"})},
		"unsupported": {
			mgr: failing(service.ErrUnsupported),
		},
		"status unsupported": {
			mgr: newSequence(map[string]error{"Status": service.ErrUnsupported}, service.StateUnknown).managerFunc(),
		},
		"another binary": {
			mgr:    newSequence(nil, service.StateRunning).managerFunc(),
			binary: filepath.Join(t.TempDir(), updateName),
		},
		"no binary": {
			mgr:    newSequence(nil, service.StateRunning).managerFunc(),
			binary: "-",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			cfg := f.config(tc.mgr)
			switch tc.binary {
			case "":
			case "-":
				cfg.ServiceBinary = ""
			default:
				cfg.ServiceBinary = tc.binary
			}

			r := runUpdate(t, cfg, f.clock)
			if r.err != nil {
				t.Fatalf("Run error = %v, want nil", r.err)
			}
			assertContains(t, "stderr", r.stderr, "no service manager runs "+f.exe, stays, "updated "+updateName)
			f.assertInstalled(t)
			assertPending(t, f)
		})
	}
}

func TestUpdateRestartsNothingForAnotherBinary(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := newSequence(nil, service.StateRunning)
	cfg := f.config(mgr.managerFunc())
	cfg.ServiceBinary = filepath.Join(t.TempDir(), updateName)

	if r := runUpdate(t, cfg, f.clock); r.err != nil {
		t.Fatalf("Run error = %v, want nil", r.err)
	}
	assertCalls(t, mgr.fakeManager)
}

func TestUpdateRestartsAServiceWhoseBinaryIsTheInstalledOneByARelativePath(t *testing.T) {
	f := newUpdateFixture(t)
	t.Chdir(filepath.Dir(f.exe))
	mgr := newSequence(nil, service.StateRunning)
	mgr.on = map[string]func(){"Restart": f.confirm(t)}
	cfg := f.config(mgr.managerFunc())
	cfg.ServiceBinary = filepath.Base(f.exe)

	if r := runUpdate(t, cfg, f.clock); r.err != nil {
		t.Fatalf("Run error = %v, want nil", r.err)
	}
	assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart")
}

func TestUpdateComparesTheServiceBinaryWithoutRegardToCaseOnlyOnWindows(t *testing.T) {
	f := newUpdateFixture(t)
	mgr := newSequence(nil, service.StateRunning)
	mgr.on = map[string]func(){"Restart": f.confirm(t)}
	cfg := f.config(mgr.managerFunc())
	cfg.ServiceBinary = filepath.Join(filepath.Dir(f.exe), strings.ToUpper(updateName))

	r := runUpdate(t, cfg, f.clock)
	if r.err != nil {
		t.Fatalf("Run error = %v, want nil", r.err)
	}
	if runtime.GOOS == "windows" {
		assertCalls(t, mgr.fakeManager, "manager", "Status", "Restart")
		return
	}
	assertCalls(t, mgr.fakeManager)
	assertContains(t, "stderr", r.stderr, "no service manager runs "+f.exe)
}

func TestUpdateWarnsWhenTheManagerFuncFails(t *testing.T) {
	f := newUpdateFixture(t)

	r := runUpdate(t, f.config(failing(service.ErrInvalidConfig)), f.clock)
	if r.err != nil {
		t.Fatalf("Run error = %v, want nil", r.err)
	}
	assertContains(t, "stderr", r.stderr, service.ErrInvalidConfig.Error(), "restart it yourself to run "+toVersion)
}

func TestUpdateRefusesWhileAnUpdateIsPending(t *testing.T) {
	f := newUpdateFixture(t)
	if err := f.machine.Begin(t.Context(), selfupdate.Pending{
		FromVersion: "v0.9.0", ToVersion: fromVersion, Target: f.exe, Backup: f.exe + ".old",
	}); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	mgr := newSequence(nil, service.StateRunning)

	r := runUpdate(t, f.config(mgr.managerFunc()), f.clock)
	if !errors.Is(r.err, update.ErrBackupInUse) {
		t.Fatalf("Run error = %v, want one matching update.ErrBackupInUse", r.err)
	}
	if n := f.downloads(); n != 0 {
		t.Errorf("downloads = %d, want 0", n)
	}
	assertCalls(t, mgr.fakeManager)
	assertOld(t, f.exe)
}

// beginFails is a selfupdate.Store that holds no update and fails every Update, running before
// first.
type beginFails struct {
	before func()
}

var errStore = errors.New("store unavailable")

func (beginFails) Load(context.Context) (selfupdate.Record, error) { return selfupdate.Record{}, nil }

func (s beginFails) Update(context.Context, func(selfupdate.Record) (selfupdate.Record, error)) error {
	if s.before != nil {
		s.before()
	}
	return errStore
}

func TestUpdateRollsBackWhenBeginFails(t *testing.T) {
	f := newUpdateFixture(t)
	m, err := selfupdate.New(beginFails{}, fromVersion)
	if err != nil {
		t.Fatalf("selfupdate.New: %v", err)
	}
	mgr := newSequence(nil, service.StateRunning)
	cfg := f.config(mgr.managerFunc())
	cfg.Machine = m

	r := runUpdate(t, cfg, f.clock)
	if !errors.Is(r.err, errStore) {
		t.Fatalf("Run error = %v, want one matching the store's", r.err)
	}
	assertContains(t, "error", r.err.Error(), "rolled back")
	assertOld(t, f.exe)
	assertCalls(t, mgr.fakeManager)
}

func TestUpdateNamesTheBackupWhenTheRollbackFailsToo(t *testing.T) {
	f := newUpdateFixture(t)
	backup := f.exe + ".old"
	m, err := selfupdate.New(beginFails{before: func() { _ = os.Remove(backup) }}, fromVersion)
	if err != nil {
		t.Fatalf("selfupdate.New: %v", err)
	}
	mgr := newSequence(nil, service.StateRunning)
	cfg := f.config(mgr.managerFunc())
	cfg.Machine = m

	r := runUpdate(t, cfg, f.clock)
	if !errors.Is(r.err, errStore) {
		t.Fatalf("Run error = %v, want one matching the store's", r.err)
	}
	assertContains(t, "error", r.err.Error(), errStore.Error(), "rolling it back failed too", backup)
	assertCalls(t, mgr.fakeManager)
}
