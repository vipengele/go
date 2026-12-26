package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon"
	"go.vipengele.org/filelock"
	"go.vipengele.org/update"
	"go.vipengele.org/update/updatetest"
)

const (
	runningVersion = "v1.0.0"
	newerVersion   = "v1.1.0"
)

// oldBinary is the content of the executable the tests update.
func oldBinary() []byte { return []byte("#!/bin/sh\necho old\n") }

// errAttr returns the error an attribute holds, or nil when it holds none: a logger with no
// redaction rule hands the error on with its type.
func errAttr(v slog.Value) error {
	err, _ := v.Any().(error)
	return err
}

// memState is an update.StateStore in memory, so that no test touches the user's state directory.
type memState struct {
	mu sync.Mutex
	st update.State
}

func (s *memState) Load(context.Context) (update.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st, nil
}

func (s *memState) Save(_ context.Context, st update.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st = st
	return nil
}

// noRelease is an update.Source that holds no release.
type noRelease struct{}

func (noRelease) Latest(context.Context, update.Channel) (update.Release, error) {
	return update.Release{}, fmt.Errorf("source: %w", update.ErrNoRelease)
}

// observingStore is a Store that calls onWrite with every record an Update stores, once it is
// stored.
type observingStore struct {
	Store

	mu      sync.Mutex
	onWrite func(Record)
}

func (s *observingStore) Update(ctx context.Context, fn func(Record) (Record, error)) error {
	var written Record
	err := s.Store.Update(ctx, func(rec Record) (Record, error) {
		next, err := fn(rec)
		written = next
		return next, err
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	onWrite := s.onWrite
	s.mu.Unlock()
	if onWrite != nil {
		onWrite(written)
	}
	return nil
}

func (s *observingStore) observe(onWrite func(Record)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onWrite = onWrite
}

// cycleEnv is a Service over a real update.Config, served by an updatetest.Server, whose
// executable, state and lock all live in temporary directories of the test.
type cycleEnv struct {
	t         *testing.T
	target    string
	storePath string
	srv       *updatetest.Server
	cfg       update.Config
	store     *observingStore
	machine   *Machine
	s         *Service[Settings]
	clock     armingClock

	exeMu sync.Mutex
	exe   string

	logMu   sync.Mutex
	records []record
}

// envOptions shapes a cycleEnv.
type envOptions struct {
	version   string
	release   string
	autoApply bool
	source    update.Source
	server    []updatetest.Option
	client    *http.Client
	preflight []update.Preflight
}

func newCycleEnv(t *testing.T, o envOptions) *cycleEnv {
	t.Helper()
	if o.version == "" {
		o.version = runningVersion
	}
	if o.release == "" {
		o.release = newerVersion
	}

	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	stateDir := t.TempDir()

	e := &cycleEnv{t: t, target: filepath.Join(dir, "tool"), storePath: filepath.Join(stateDir, "selfupdate.json")}
	e.exe = e.target
	if err := os.WriteFile(e.target, oldBinary(), 0o755); err != nil {
		t.Fatal(err)
	}

	identity := spec.Identity{Name: "tool", Owner: "acme", Repo: "tool", EnvPrefix: "TOOL", DirName: "tool"}
	e.srv = updatetest.NewServer(t, updatetest.NewRelease(t, "acme", "tool", o.release, "tool"), o.server...)
	source := o.source
	if source == nil {
		gh := update.NewGitHubSource(identity, e.srv.Client())
		gh.WebURL = e.srv.WebURL()
		gh.APIURL = e.srv.APIURL()
		source = gh
	}

	client := o.client
	if client == nil {
		client = e.srv.Client()
	}

	e.cfg = update.Config{
		Identity:    identity,
		TrustedKeys: []string{e.srv.PublicKey()},
		Version:     o.version,
		Source:      source,
		HTTPClient:  client,
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		TempDir:     t.TempDir(),
		StateDir:    stateDir,
		StateStore:  &memState{},
		Locker:      filelock.New(filepath.Join(stateDir, "update.lock")),
		Executable:  e.executable,
		InContainer: func() bool { return false },
		IsTerminal:  func() bool { return false },
		Preflight:   o.preflight,
	}

	// The Machine logs to the Service's logger, so a check's records include those of Machine.Apply,
	// and counts as supervised, so a successful install warns of nothing.
	logger := logging.Wrap(captureHandler{mu: &e.logMu, records: &e.records}, logging.HandlerOptions{})
	e.store = &observingStore{Store: NewFileStore(e.storePath)}
	e.clock = newArmingClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	m, err := New(e.store, o.version, WithClock(e.clock), WithLogger(logger), WithSupervisorCheck("", supervised))
	if err != nil {
		t.Fatal(err)
	}
	e.machine = m

	settings := Settings{AutoApply: o.autoApply}
	s, err := NewService(e.cfg, m, settings, func(s Settings) Settings { return s },
		WithServiceLogger(logger), WithServiceClock(e.clock))
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	e.s = s
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), failAfter)
		defer cancel()
		if err := s.Stop(ctx); err != nil {
			t.Errorf("cleanup Stop() = %v", err)
		}
	})

	return e
}

func (e *cycleEnv) executable() (string, error) {
	e.exeMu.Lock()
	defer e.exeMu.Unlock()
	return e.exe, nil
}

func (e *cycleEnv) setExecutable(path string) {
	e.exeMu.Lock()
	defer e.exeMu.Unlock()
	e.exe = path
}

// run runs one check.
func (e *cycleEnv) run() error {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(e.t.Context(), failAfter)
	defer cancel()
	return e.s.check.run(ctx)
}

// runSwallowed runs one check and fails the test unless it returned nil.
func (e *cycleEnv) runSwallowed() {
	e.t.Helper()
	if err := e.run(); err != nil {
		e.t.Fatalf("check = %v, want nil", err)
	}
}

// runInstalls runs one check and fails the test unless it installed newerVersion.
func (e *cycleEnv) runInstalls() {
	e.t.Helper()
	if err := e.run(); !daemon.RestartRequested(err) {
		e.t.Fatalf("check = %v, want a requested restart", err)
	}
	if rec := e.record(); rec.Status != StatusPending || rec.ToVersion != newerVersion {
		e.t.Fatalf("record = %+v, want pending for %s", rec, newerVersion)
	}
	e.wantTarget(updatetest.ReleaseExecutable(e.t, newerVersion))
}

// updatedMachine returns the Machine of the installed newerVersion build.
func (e *cycleEnv) updatedMachine() *Machine {
	e.t.Helper()
	m, err := New(e.store, newerVersion, WithClock(e.clock))
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

// failBoots boots the installed newerVersion until it is rolled back and then boots the restored
// build.
func (e *cycleEnv) failBoots() {
	e.t.Helper()
	updated := e.updatedMachine()
	for boot := 1; boot <= defaultMaxBootAttempts+1; boot++ {
		rolledBack, err := updated.Boot(e.t.Context())
		if want := boot > defaultMaxBootAttempts; err != nil || rolledBack != want {
			e.t.Fatalf("boot %d of the update = %v, %v, want %v, nil", boot, rolledBack, err, want)
		}
	}
	if rolledBack, err := e.machine.Boot(e.t.Context()); err != nil || rolledBack {
		e.t.Fatalf("boot of the restored build = %v, %v, want false, nil", rolledBack, err)
	}
	e.wantTarget(oldBinary())
}

// clearLogs forgets the records logged so far.
func (e *cycleEnv) clearLogs() {
	e.logMu.Lock()
	defer e.logMu.Unlock()
	e.records = nil
}

// logged fails the test unless exactly one record with msg was logged, at level, and returns it.
func (e *cycleEnv) logged(level slog.Level, msg string) record {
	e.t.Helper()
	e.logMu.Lock()
	defer e.logMu.Unlock()
	var found []record
	for _, rec := range e.records {
		if rec.msg == msg {
			found = append(found, rec)
		}
	}
	if len(found) != 1 {
		e.t.Fatalf("records with %q = %d, want 1; all: %+v", msg, len(found), e.records)
	}
	if found[0].level != level {
		e.t.Fatalf("%q logged at %v, want %v", msg, found[0].level, level)
	}
	return found[0]
}

// noWarnings fails the test if any record was logged at Warn or above.
func (e *cycleEnv) noWarnings() {
	e.t.Helper()
	e.logMu.Lock()
	defer e.logMu.Unlock()
	for _, rec := range e.records {
		if rec.level >= slog.LevelWarn {
			e.t.Fatalf("logged %q at %v, want nothing at Warn", rec.msg, rec.level)
		}
	}
}

func (e *cycleEnv) record() Record {
	e.t.Helper()
	rec, err := e.machine.State(e.t.Context())
	if err != nil {
		e.t.Fatalf("State() error = %v", err)
	}
	return rec
}

func (e *cycleEnv) wantTarget(want []byte) {
	e.t.Helper()
	got, err := os.ReadFile(e.target)
	if err != nil {
		e.t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		e.t.Fatalf("target holds %q, want %q", got, want)
	}
}

func (e *cycleEnv) wantNoDownload() {
	e.t.Helper()
	for _, target := range []updatetest.Target{updatetest.TargetArchive, updatetest.TargetChecksums, updatetest.TargetSignature} {
		if n := e.srv.Requests(target); n != 0 {
			e.t.Fatalf("%v requests = %d, want 0", target, n)
		}
	}
}

func (e *cycleEnv) wantNoBackup() {
	e.t.Helper()
	if _, err := os.Stat(e.target + ".old"); !errors.Is(err, os.ErrNotExist) {
		e.t.Fatalf("stat backup = %v, want it absent", err)
	}
}

func TestServiceOfADevelopmentBuildSchedulesNothing(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{version: "dev", autoApply: true})

	if err := e.s.Start(t.Context()); err != nil {
		t.Fatalf("Start() = %v", err)
	}
	if err := e.s.Start(t.Context()); !errors.Is(err, errServiceStarted) {
		t.Fatalf("second Start() = %v, want errServiceStarted", err)
	}
	select {
	case d := <-e.s.sched.clock.(armingClock).armed:
		t.Fatalf("armed a timer for %v, want none", d)
	default:
	}
	rec := e.logged(slog.LevelInfo, msgDevelopmentBuild)
	if got := rec.attrs["version"].String(); got != "dev" {
		t.Errorf("version attr = %q, want dev", got)
	}
	select {
	case <-e.s.Done():
		t.Fatal("Done closed before Stop")
	default:
	}

	if err := e.s.Stop(t.Context()); err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	select {
	case <-e.s.Done():
	default:
		t.Fatal("Done open after Stop")
	}
	if err := e.s.Err(); err != nil {
		t.Errorf("Err() = %v, want nil", err)
	}
	if n := e.srv.Requests(updatetest.TargetLatest) + e.srv.Requests(updatetest.TargetLatestAPI); n != 0 {
		t.Errorf("latest requests = %d, want 0", n)
	}
}

func TestServiceOfADevelopmentBuildStoppedBeforeStart(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{version: "dev"})

	if err := e.s.Stop(t.Context()); err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	if err := e.s.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start() after Stop = %v, want context.Canceled", err)
	}
}

func TestServiceOfAReleaseSchedulesTheFirstCheck(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{})

	if err := e.s.Start(t.Context()); err != nil {
		t.Fatalf("Start() = %v", err)
	}
	select {
	case <-e.s.sched.clock.(armingClock).armed:
	case <-time.After(failAfter):
		t.Fatal("the service armed no timer")
	}
}

func TestReloadAppliesSettings(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{})

	if err := e.s.Reload(t.Context(), Settings{AutoApply: true, Interval: 2 * time.Hour}); err != nil {
		t.Fatalf("Reload() = %v", err)
	}
	if !e.s.sched.autoApply() {
		t.Error("autoApply() = false after a reload turning it on")
	}
	if err := e.s.Reload(t.Context(), Settings{Interval: time.Minute}); err != nil {
		t.Fatalf("Reload() of an invalid interval = %v, want nil", err)
	}
}

func TestCycleWithNoReleaseLogsAtDebug(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{source: noRelease{}, autoApply: true})

	e.runSwallowed()

	e.logged(slog.LevelDebug, msgNoRelease)
	e.noWarnings()
	e.wantNoDownload()
}

func TestCycleUpToDateLogsAtDebug(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{release: runningVersion, autoApply: true})

	e.runSwallowed()

	rec := e.logged(slog.LevelDebug, msgUpToDate)
	if got := rec.attrs["latest"].String(); got != runningVersion {
		t.Errorf("latest attr = %q, want %q", got, runningVersion)
	}
	e.noWarnings()
	e.wantNoDownload()
	e.wantTarget(oldBinary())
}

func TestCycleWithAutoApplyOffReportsTheUpdate(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{})

	e.runSwallowed()

	rec := e.logged(slog.LevelInfo, msgAvailable)
	if got := rec.attrs["latest"].String(); got != newerVersion {
		t.Errorf("latest attr = %q, want %q", got, newerVersion)
	}
	e.noWarnings()
	e.wantNoDownload()
	e.wantTarget(oldBinary())
	if got := e.record().Status; got != StatusIdle {
		t.Errorf("status = %v, want idle", got)
	}
}

func TestCycleWithAnUpdatePendingSkips(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{autoApply: true})
	pending := Pending{FromVersion: "v0.9.0", ToVersion: runningVersion, Target: e.target, Backup: e.target + ".old"}
	if err := e.machine.Begin(t.Context(), pending); err != nil {
		t.Fatal(err)
	}

	e.runSwallowed()

	e.logged(slog.LevelInfo, msgPendingSkipped)
	e.noWarnings()
	if n := e.srv.Requests(updatetest.TargetLatest) + e.srv.Requests(updatetest.TargetLatestAPI); n != 0 {
		t.Errorf("latest requests = %d, want 0", n)
	}
	e.wantNoDownload()
	e.wantTarget(oldBinary())
}

// A test that installs runs the staged binary, so it does not call t.Parallel: a process forked
// by a parallel test would hold the staged file open for writing, and its exec would fail with
// ETXTBSY.

func TestCycleInstallsAndRequiresARestart(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})

	var (
		mu       sync.Mutex
		atRecord []byte
	)
	e.store.observe(func(rec Record) {
		if rec.Status != StatusPending {
			return
		}
		b, err := os.ReadFile(e.target)
		if err != nil {
			t.Errorf("reading the target when pending was stored: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		atRecord = b
	})

	err := e.run()

	if !errors.Is(err, daemon.ErrRestartRequired) || !daemon.RestartRequested(err) {
		t.Fatalf("check = %v, want a requested restart", err)
	}
	mu.Lock()
	if !bytes.Equal(atRecord, oldBinary()) {
		t.Errorf("target when pending was stored = %q, want the previous binary", atRecord)
	}
	mu.Unlock()

	rec := e.record()
	want := Record{
		Status:      StatusPending,
		FromVersion: runningVersion,
		ToVersion:   newerVersion,
		Target:      e.target,
		Backup:      e.target + ".old",
	}
	if rec.Status != want.Status || rec.FromVersion != want.FromVersion || rec.ToVersion != want.ToVersion ||
		rec.Target != want.Target || rec.Backup != want.Backup {
		t.Errorf("record = %+v, want %+v", rec, want)
	}

	e.wantTarget(updatetest.ReleaseExecutable(t, newerVersion))
	backup, err := os.ReadFile(e.target + ".old")
	if err != nil {
		t.Fatalf("the backup was not kept: %v", err)
	}
	if !bytes.Equal(backup, oldBinary()) {
		t.Errorf("backup holds %q, want the previous binary", backup)
	}
	e.noWarnings()
}

func TestCycleApplyFailingBeforeTheHookLeavesTheRecordIdle(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true, server: []updatetest.Option{updatetest.BadChecksum()}})

	e.runSwallowed()

	rec := e.logged(slog.LevelWarn, msgApplyFailed)
	var mismatch *update.ChecksumMismatchError
	if !errors.As(errAttr(rec.attrs["err"]), &mismatch) {
		t.Errorf("err attr = %v, want a checksum mismatch", rec.attrs["err"])
	}
	if got := e.record().Status; got != StatusIdle {
		t.Errorf("status = %v, want idle", got)
	}
	e.wantTarget(oldBinary())
	e.wantNoBackup()
}

func TestCycleInstallFailingAfterTheHookAbandonsTheUpdate(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})

	// Once pending is stored, the executable resolves to a file in another directory, so Install
	// refuses the staged binary before it renames anything.
	elsewhere := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(elsewhere, oldBinary(), 0o755); err != nil {
		t.Fatal(err)
	}
	e.store.observe(func(rec Record) {
		if rec.Status == StatusPending {
			e.setExecutable(elsewhere)
		}
	})

	e.runSwallowed()

	failed := e.logged(slog.LevelWarn, msgApplyFailed)
	if err := errAttr(failed.attrs["err"]); err == nil || errors.Is(err, ErrNoPendingUpdate) {
		t.Errorf("err attr = %v, want the install's failure with no failed abandon", failed.attrs["err"])
	}
	rec := e.record()
	if rec.Status != StatusRolledBack || rec.ToVersion != newerVersion || rec.Reason == "" {
		t.Errorf("record = %+v, want rolled_back for %s with a reason", rec, newerVersion)
	}
	if rec.FailedRounds != 0 {
		t.Errorf("FailedRounds = %d, want 0: the build never ran", rec.FailedRounds)
	}
	e.wantTarget(oldBinary())
	e.wantNoBackup()

	e.store.observe(nil)
	e.setExecutable(e.target)

	if err := e.run(); !errors.Is(err, daemon.ErrRestartRequired) {
		t.Fatalf("retried check = %v, want ErrRestartRequired", err)
	}
	if rec := e.record(); rec.Status != StatusPending || rec.ToVersion != newerVersion {
		t.Errorf("record after the retry = %+v, want pending for %s", rec, newerVersion)
	}
	e.wantTarget(updatetest.ReleaseExecutable(t, newerVersion))
}

func TestCycleRestoreErrorLeavesTheUpdatePending(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{autoApply: true})

	// The executable's path may hold no binary after a *RestoreError, which no real install
	// produces on demand; the install calls the hook and then fails with one.
	e.s.check.install = failAfterBegin(func(_ context.Context, plan update.InstallPlan) error {
		return &update.RestoreError{
			Path:       plan.Target,
			Backup:     plan.Backup,
			Err:        errors.New("rename staged: refused"),
			RestoreErr: errors.New("rename backup: refused"),
		}
	})

	e.runSwallowed()

	rec := e.logged(slog.LevelWarn, msgRestorePending)
	if got := rec.attrs["backup"].String(); got != e.target+".old" {
		t.Errorf("backup attr = %q, want %q", got, e.target+".old")
	}
	if got := e.record(); got.Status != StatusPending || got.ToVersion != newerVersion {
		t.Errorf("record = %+v, want pending for %s", got, newerVersion)
	}
}

func TestCycleBeginRefusedByAPendingUpdateSkipsTheInstall(t *testing.T) {
	var e *cycleEnv
	other := Pending{FromVersion: runningVersion, ToVersion: "v1.2.0", Target: "/elsewhere/tool", Backup: "/elsewhere/tool.old"}
	// Another process records its own update once this check has found the release idle and
	// staged it.
	e = newCycleEnv(t, envOptions{autoApply: true, preflight: []update.Preflight{
		func(ctx context.Context, _ update.StagedBinary) error {
			m, err := New(NewFileStore(e.storePath), runningVersion)
			if err != nil {
				return err
			}
			return m.Begin(ctx, other)
		},
	}})

	e.runSwallowed()

	e.logged(slog.LevelInfo, msgBeginPending)
	e.noWarnings()
	if rec := e.record(); rec.Status != StatusPending || rec.ToVersion != other.ToVersion {
		t.Errorf("record = %+v, want the other update pending", rec)
	}
	e.wantTarget(oldBinary())
	e.wantNoBackup()
}

func TestNewServiceSetsANilBackupGuardToTheMachine(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{})

	if e.cfg.BackupGuard != nil {
		t.Fatal("the test's Config carries a BackupGuard")
	}
	if got, ok := e.s.check.cfg.BackupGuard.(*Machine); !ok || got != e.machine {
		t.Errorf("BackupGuard = %v, want the Machine", e.s.check.cfg.BackupGuard)
	}

	e.cfg.BackupGuard = e.machine
	s, err := NewService(e.cfg, e.machine, Settings{}, func(s Settings) Settings { return s })
	if err != nil {
		t.Fatalf("NewService() with the Machine as BackupGuard = %v", err)
	}
	if got := s.check.cfg.BackupGuard; got != e.machine {
		t.Errorf("BackupGuard = %v, want the Machine", got)
	}
}

// otherGuard is a BackupGuard that is not a Machine.
type otherGuard struct{}

func (otherGuard) BackupInUse(context.Context) (bool, error) { return false, nil }

func TestNewServiceRefuses(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{})
	another, err := New(NewFileStore(e.storePath), runningVersion)
	if err != nil {
		t.Fatal(err)
	}
	identity := func(s Settings) Settings { return s }

	tests := []struct {
		name       string
		cfg        func() update.Config
		machine    *Machine
		settings   Settings
		settingsOf func(Settings) Settings
	}{
		{name: "another Machine as BackupGuard", cfg: func() update.Config {
			c := e.cfg
			c.BackupGuard = another
			return c
		}, machine: e.machine, settingsOf: identity},
		{name: "a guard that is not a Machine", cfg: func() update.Config {
			c := e.cfg
			c.BackupGuard = otherGuard{}
			return c
		}, machine: e.machine, settingsOf: identity},
		{name: "nil machine", cfg: func() update.Config { return e.cfg }, settingsOf: identity},
		{name: "nil settings function", cfg: func() update.Config { return e.cfg }, machine: e.machine},
		{name: "invalid Config", cfg: func() update.Config { return update.Config{} }, machine: e.machine, settingsOf: identity},
		{name: "invalid Settings", cfg: func() update.Config { return e.cfg }, machine: e.machine,
			settings: Settings{Interval: time.Minute}, settingsOf: identity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if s, err := NewService(tt.cfg(), tt.machine, tt.settings, tt.settingsOf); err == nil {
				t.Fatalf("NewService() = %v, nil; want an error", s)
			}
		})
	}
}

// failingSource is an update.Source whose every lookup fails with err.
type failingSource struct{ err error }

func (s failingSource) Latest(context.Context, update.Channel) (update.Release, error) {
	return update.Release{}, s.err
}

func TestCycleSourceFailureWarns(t *testing.T) {
	t.Parallel()
	unreachable := errors.New("source unreachable")
	e := newCycleEnv(t, envOptions{source: failingSource{err: unreachable}, autoApply: true})

	e.runSwallowed()

	rec := e.logged(slog.LevelWarn, msgCheckFailed)
	if !errors.Is(errAttr(rec.attrs["err"]), unreachable) {
		t.Errorf("err attr = %v, want %v", rec.attrs["err"], unreachable)
	}
}

func TestCycleOnACorruptRecordWarnsAndChecksNothing(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{autoApply: true})
	if err := os.WriteFile(e.storePath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	e.runSwallowed()

	e.logged(slog.LevelWarn, msgCheckFailed)
	if n := e.srv.Requests(updatetest.TargetLatest) + e.srv.Requests(updatetest.TargetLatestAPI); n != 0 {
		t.Errorf("latest requests = %d, want 0", n)
	}
}

func TestCycleEndedByItsTimeoutLogsTheCauseAtDebug(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{autoApply: true})
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(context.DeadlineExceeded)

	if err := e.s.check.run(ctx); err != nil {
		t.Fatalf("check = %v, want nil", err)
	}

	rec := e.logged(slog.LevelDebug, msgCheckFailed)
	if !errors.Is(errAttr(rec.attrs["cause"]), context.DeadlineExceeded) {
		t.Errorf("cause attr = %v, want context.DeadlineExceeded", rec.attrs["cause"])
	}
	e.noWarnings()
}

func TestServiceEndsWithARequiredRestartOnceItHasInstalled(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})
	clock := e.s.sched.clock.(armingClock)

	if got := e.s.Name(); got != defaultName {
		t.Errorf("Name() = %q, want %q", got, defaultName)
	}
	if err := e.s.Start(t.Context()); err != nil {
		t.Fatalf("Start() = %v", err)
	}
	var delay time.Duration
	select {
	case delay = <-clock.armed:
	case <-time.After(failAfter):
		t.Fatal("the service armed no timer")
	}
	if err := e.s.Err(); err != nil {
		t.Fatalf("Err() before the end = %v, want nil", err)
	}
	clock.Advance(delay)

	select {
	case <-e.s.Done():
	case <-time.After(failAfter):
		t.Fatal("the service did not end after installing")
	}
	if err := e.s.Err(); !daemon.RestartRequested(err) {
		t.Fatalf("Err() = %v, want a requested restart", err)
	}
	e.wantTarget(updatetest.ReleaseExecutable(t, newerVersion))
}

func TestCycleWhoseConfigDoesNotResolveWarnsAndChecksNothing(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{autoApply: true})

	// An empty StateDir is resolved from the environment when the check runs, and with no
	// variable set and no home directory it cannot be.
	cfg := e.cfg
	cfg.StateDir = ""
	cfg.Getenv = func(string) string { return "" }
	cfg.UserHomeDir = func() (string, error) { return "", errors.New("no home directory") }
	s, err := NewService(cfg, e.machine, Settings{AutoApply: true}, func(s Settings) Settings { return s },
		WithServiceLogger(logging.Wrap(captureHandler{mu: &e.logMu, records: &e.records}, logging.HandlerOptions{})))
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	if err := s.check.run(t.Context()); err != nil {
		t.Fatalf("check = %v, want nil", err)
	}

	e.logged(slog.LevelWarn, msgCheckFailed)
	if n := e.srv.Requests(updatetest.TargetLatest) + e.srv.Requests(updatetest.TargetLatestAPI); n != 0 {
		t.Errorf("latest requests = %d, want 0", n)
	}
}

// fixedSource is an update.Source whose latest release is rel.
type fixedSource struct{ rel update.Release }

func (s fixedSource) Latest(context.Context, update.Channel) (update.Release, error) {
	return s.rel, nil
}

func TestCycleReleaseWithoutThePlatformsAssetsWarnsAndDownloadsNothing(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{
		autoApply: true,
		source:    fixedSource{rel: update.Release{Tag: newerVersion, Assets: []update.Asset{}}},
	})

	e.runSwallowed()

	rec := e.logged(slog.LevelWarn, msgApplyFailed)
	var noAsset *update.AssetNotFoundError
	if !errors.As(errAttr(rec.attrs["err"]), &noAsset) {
		t.Errorf("err attr = %v, want a missing asset", rec.attrs["err"])
	}
	if got := e.record().Status; got != StatusIdle {
		t.Errorf("status = %v, want idle", got)
	}
	e.wantNoDownload()
	e.wantTarget(oldBinary())
}

func TestCycleInstallFailingAfterAnotherProcessSettledTheRecordWarns(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{autoApply: true})

	// Another process settles the pending record between the hook and the failure of the install,
	// so Machine.Apply finds nothing pending to abandon.
	errRename := errors.New("rename staged: refused")
	e.s.check.install = failAfterBegin(func(ctx context.Context, _ update.InstallPlan) error {
		other, err := New(NewFileStore(e.storePath), runningVersion)
		if err != nil {
			return err
		}
		if err := other.Abandon(ctx, "settled elsewhere"); err != nil {
			return err
		}
		return errRename
	})

	e.runSwallowed()

	rec := e.logged(slog.LevelWarn, msgApplyFailed)
	if err := errAttr(rec.attrs["err"]); !errors.Is(err, errRename) || !errors.Is(err, ErrNoPendingUpdate) {
		t.Errorf("err attr = %v, want the install's failure and ErrNoPendingUpdate", rec.attrs["err"])
	}
	if got := e.record(); got.Status != StatusRolledBack || got.Reason != "settled elsewhere" {
		t.Errorf("record = %+v, want rolled_back by the other process", got)
	}
}

// tokenURLError is the failure of a request whose URL carries a credential, as an HTTP client
// reports it.
func tokenURLError() error {
	return &url.Error{Op: "Get", URL: "https://assets.example/tool?token=s3cret", Err: errors.New("connection refused")}
}

// wantRedacted fails t unless the error rec holds under "err" wraps cause and names its URL with
// the token stripped.
func wantRedacted(t *testing.T, rec record, cause error) {
	t.Helper()
	err := errAttr(rec.attrs["err"])
	if !errors.Is(err, cause) {
		t.Fatalf("%q err attr = %v, want one wrapping %v", rec.msg, rec.attrs["err"], cause)
	}
	if got := err.Error(); strings.Contains(got, "s3cret") || !strings.Contains(got, `"https://assets.example/tool[redacted]"`) {
		t.Errorf("%q err attr = %q, want the URL without its token", rec.msg, got)
	}
}

func TestCycleLogsAFailedInstallWithoutURLCredentials(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{autoApply: true})
	cause := tokenURLError()
	e.s.check.install = func(context.Context, update.Config, update.Selection,
		func(context.Context, update.InstallPlan) error, ...update.ApplyOption,
	) (*update.Installed, error) {
		return nil, fmt.Errorf("download: %w", cause)
	}

	e.runSwallowed()

	wantRedacted(t, e.logged(slog.LevelWarn, msgApplyFailed), cause)
}

func TestCycleLogsAFailedCheckWithoutURLCredentials(t *testing.T) {
	t.Parallel()
	cause := tokenURLError()
	e := newCycleEnv(t, envOptions{source: failingSource{err: cause}})

	e.runSwallowed()

	wantRedacted(t, e.logged(slog.LevelWarn, msgCheckFailed), cause)
}

func TestCycleLogsTheReasonOfARollbackWithoutURLCredentials(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{autoApply: true})
	rec := e.rolledBackRecord(newerVersion)
	rec.Reason = "health check: " + tokenURLError().Error()
	if err := e.store.Update(t.Context(), put(rec)); err != nil {
		t.Fatal(err)
	}

	e.runSwallowed()

	if got := e.logged(slog.LevelWarn, msgRetryLater).attrs["reason"].String(); got != "[redacted]" {
		t.Errorf("reason attr = %q, want it withheld", got)
	}
}

// update prints the asset's URL in error types of its own, so its real errors are what the record is
// checked with. The checksums file is the first asset a download requests.
func TestCycleLogsTheErrorsOfUpdateWithoutURLCredentials(t *testing.T) {
	t.Parallel()

	isA := func(target any) func(error) bool { return func(err error) bool { return errors.As(err, target) } }
	hang := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	refuse := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, body, r.RequestURI)
		}
	}
	tests := []struct {
		name    string
		client  *http.Client
		handler http.HandlerFunc
		want    func(error) bool
	}{
		{
			name:    "refused with a 403",
			handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
			want:    isA(new(*update.StatusError)),
		},
		{name: "refused with a plain body", handler: refuse("Cannot GET %s"), want: isA(new(*update.StatusError))},
		{name: "refused with a body of several lines", handler: refuse("denied\n\ntarget: %s\nid: s3cret\n"), want: isA(new(*update.StatusError))},
		{
			name:    "refused with a JSON body",
			handler: refuse(`{"target":"%s","url":"https:\/\/user:s3cret@h\/p"}`),
			want:    isA(new(*update.StatusError)),
		},
		{
			name: "truncated body",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				_, _ = w.Write([]byte("short"))
			},
			want: func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) },
		},
		{
			name: "size limit",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "1099511627776")
				w.WriteHeader(http.StatusOK)
			},
			want: isA(new(*update.SizeLimitError)),
		},
		{
			name:    "timeout",
			client:  &http.Client{Timeout: 100 * time.Millisecond},
			handler: hang,
			want:    isA(new(*update.TimeoutError)),
		},
		{
			name:   "timeout after a redirect",
			client: &http.Client{Timeout: 100 * time.Millisecond},
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/signed" {
					hang(w, r)
					return
				}
				http.Redirect(w, r, "/signed?sig=s3cret", http.StatusFound)
			},
			want: isA(new(*update.TimeoutError)),
		},
		{
			name: "unparsable redirect",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "https://cdn.example/%zz?sig=s3cret")
				w.WriteHeader(http.StatusFound)
			},
			want: isA(new(*url.Error)),
		},
		{
			name: "unparsable relative redirect with a fragment after a space",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "/cb%zz #access_token=s3cret")
				w.WriteHeader(http.StatusFound)
			},
			want: isA(new(*url.Error)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assets := httptest.NewServer(tt.handler)
			t.Cleanup(assets.Close)

			host := strings.TrimPrefix(assets.URL, "http://")
			rel := update.Release{Tag: newerVersion}
			for _, name := range []string{
				updatetest.ArchiveName("tool", runtime.GOOS, runtime.GOARCH, "tar.gz"),
				updatetest.ArchiveName("tool", runtime.GOOS, runtime.GOARCH, "zip"),
				"checksums.txt", "checksums.txt.minisig",
			} {
				rel.Assets = append(rel.Assets, update.Asset{Name: name, URL: "http://user:s3cret@" + host + "/" + name + "?token=s3cret"})
			}
			e := newCycleEnv(t, envOptions{autoApply: true, source: fixedSource{rel: rel}, client: tt.client})

			e.runSwallowed()

			err := errAttr(e.logged(slog.LevelWarn, msgApplyFailed).attrs["err"])
			if !tt.want(err) {
				t.Fatalf("err attr = %#v, not the failure the case is about", err)
			}
			if got := err.Error(); strings.Contains(got, "s3cret") || !strings.Contains(got, "[redacted]") {
				t.Errorf("err attr = %q, want the asset's URL replaced", got)
			}
		})
	}
}

func TestCycleRetriesARolledBackReleaseAfterGrowingWaits(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})
	const day = 24 * time.Hour

	e.runInstalls()
	for _, wait := range []time.Duration{day, 2 * day, 4 * day, 7 * day, 7 * day} {
		e.failBoots()
		rolledBack := e.clock.Now()
		e.clearLogs()

		e.clock.Advance(wait - time.Second)
		e.runSwallowed()

		rec := e.logged(slog.LevelWarn, msgRetryLater)
		if got := rec.attrs["latest"].String(); got != newerVersion {
			t.Errorf("latest attr = %q, want %q", got, newerVersion)
		}
		if got, want := rec.attrs["reason"].String(), e.record().Reason; got != want || got == "" {
			t.Errorf("reason attr = %q, want the rollback's reason %q", got, want)
		}
		if got, want := rec.attrs["retry_at"].Time(), rolledBack.Add(wait); !got.Equal(want) {
			t.Errorf("retry_at attr = %v, want %v", got, want)
		}
		if got := e.record().Status; got != StatusRolledBack {
			t.Errorf("status = %v, want rolled_back", got)
		}
		e.wantTarget(oldBinary())

		e.clock.Advance(time.Second)
		e.runInstalls()
	}
}

func TestCycleRetryThatConfirmsEndsConfirmed(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})

	e.runInstalls()
	e.failBoots()
	e.clock.Advance(24 * time.Hour)
	e.runInstalls()

	updated := e.updatedMachine()
	if rolledBack, err := updated.Boot(t.Context()); err != nil || rolledBack {
		t.Fatalf("Boot() of the retried build = %v, %v, want false, nil", rolledBack, err)
	}
	if err := updated.Confirm(t.Context()); err != nil {
		t.Fatalf("Confirm() = %v", err)
	}
	if rec := e.record(); rec.Status != StatusConfirmed || rec.ToVersion != newerVersion {
		t.Errorf("record = %+v, want confirmed for %s", rec, newerVersion)
	}
	e.wantTarget(updatetest.ReleaseExecutable(t, newerVersion))
}

// rolledBackRecord is the record of version rolled back just now after one failed round.
func (e *cycleEnv) rolledBackRecord(version string) Record {
	return Record{
		Status:       StatusRolledBack,
		FromVersion:  runningVersion,
		ToVersion:    version,
		Target:       e.target,
		Backup:       e.target + ".old",
		FailedRounds: 1,
		Reason:       "database unreachable",
		StartedAt:    e.clock.Now(),
		UpdatedAt:    e.clock.Now(),
	}
}

func TestCycleInstallsANewerReleaseWithinTheWait(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})
	if err := e.store.Update(t.Context(), put(e.rolledBackRecord("v1.0.5"))); err != nil {
		t.Fatal(err)
	}

	e.runInstalls()

	if got := e.record().FailedRounds; got != 0 {
		t.Errorf("FailedRounds = %d, want 0 for another version", got)
	}
	e.noWarnings()
}

func TestApplyInstallsARolledBackReleaseWithinTheWait(t *testing.T) {
	f := newApplyFixture(t)
	store := storeWith(t, Record{
		Status: StatusRolledBack, ToVersion: newVersion, FailedRounds: 1, UpdatedAt: testTime(),
	})
	m, _ := newApplyMachine(t, store)

	if err := m.Apply(t.Context(), f.cfg, f.sel); !daemon.RestartRequested(err) {
		t.Fatalf("Apply() = %v, want a requested restart", err)
	}
	if got := load(t, store); got.Status != StatusPending || got.FailedRounds != 1 {
		t.Errorf("record = %+v, want pending with the failed round kept", got)
	}
}

func TestCycleWithAutoApplyOffReportsARolledBackReleaseWithinTheWait(t *testing.T) {
	t.Parallel()
	e := newCycleEnv(t, envOptions{})
	if err := e.store.Update(t.Context(), put(e.rolledBackRecord(newerVersion))); err != nil {
		t.Fatal(err)
	}

	e.runSwallowed()

	e.logged(slog.LevelInfo, msgAvailable)
	e.noWarnings()
}

func TestCycleWaitsWhenTheClockStepsBackAfterARollback(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]time.Duration{
		"by hours":               3 * time.Hour,
		"by as much as the wait": 24 * time.Hour,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newCycleEnv(t, envOptions{autoApply: true})
			rec := e.rolledBackRecord(newerVersion)
			rec.UpdatedAt = e.clock.Now().Add(back)
			if err := e.store.Update(t.Context(), put(rec)); err != nil {
				t.Fatal(err)
			}

			e.runSwallowed()

			e.logged(slog.LevelWarn, msgRetryLater)
			e.wantTarget(oldBinary())
		})
	}
}

func TestCycleDoesNotWaitOnARollbackRecordedFarInTheFuture(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})
	rec := e.rolledBackRecord(newerVersion)
	rec.UpdatedAt = e.clock.Now().AddDate(1, 0, 0)
	if err := e.store.Update(t.Context(), put(rec)); err != nil {
		t.Fatal(err)
	}

	e.runInstalls()
}

func TestCycleRetryThatDoesNotInstallRestartsTheWaitWithoutAddingARound(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})
	if err := e.store.Update(t.Context(), put(e.rolledBackRecord(newerVersion))); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(24 * time.Hour)
	install := e.s.check.install
	e.s.check.install = failAfterBegin(func(context.Context, update.InstallPlan) error {
		return errors.New("rename staged: refused")
	})

	e.runSwallowed()

	e.logged(slog.LevelWarn, msgApplyFailed)
	if rec := e.record(); rec.Status != StatusRolledBack || rec.FailedRounds != 1 {
		t.Fatalf("record = %+v, want rolled_back with 1 failed round", rec)
	}

	e.s.check.install = install
	failed := e.clock.Now()
	e.clock.Advance(24*time.Hour - time.Second)
	e.runSwallowed()

	if got, want := e.logged(slog.LevelWarn, msgRetryLater).attrs["retry_at"].Time(), failed.Add(24*time.Hour); !got.Equal(want) {
		t.Errorf("retry_at attr = %v, want %v", got, want)
	}

	e.clock.Advance(time.Second)
	e.runInstalls()
}

func TestCycleWaitsAfterABuildThatNeverBootedIsReplacedByHand(t *testing.T) {
	e := newCycleEnv(t, envOptions{autoApply: true})

	e.runInstalls()
	if err := os.Rename(e.target+".old", e.target); err != nil {
		t.Fatal(err)
	}
	if rolledBack, err := e.machine.Boot(t.Context()); err != nil || rolledBack {
		t.Fatalf("Boot() of the restored build = %v, %v, want false, nil", rolledBack, err)
	}
	if rec := e.record(); rec.Status != StatusRolledBack || rec.BootAttempts != 0 {
		t.Fatalf("record = %+v, want rolled_back with no boot attempt", rec)
	}
	restored := e.clock.Now()

	e.clock.Advance(24*time.Hour - time.Second)
	e.runSwallowed()

	if got, want := e.logged(slog.LevelWarn, msgRetryLater).attrs["retry_at"].Time(), restored.Add(24*time.Hour); !got.Equal(want) {
		t.Errorf("retry_at attr = %v, want %v", got, want)
	}
	e.wantTarget(oldBinary())

	e.clock.Advance(time.Second)
	e.runInstalls()
}
