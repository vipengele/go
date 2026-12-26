package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/daemon"
	"go.vipengele.org/daemon/daemontest"
	"go.vipengele.org/host"
	"go.vipengele.org/update/updatetest"
)

// decidedStore is a Store that calls decided, when set, with every record an Update decided on,
// before it is stored.
type decidedStore struct {
	Store
	decided func(Record)
}

func (s *decidedStore) Update(ctx context.Context, fn func(Record) (Record, error)) error {
	return s.Store.Update(ctx, func(rec Record) (Record, error) {
		next, err := fn(rec)
		if err == nil && s.decided != nil {
			s.decided(next)
		}
		return next, err
	})
}

// installation is a daemon's binary on disk with its update record and instance lock, which outlive
// each process of the daemon. boot stands for one process.
type installation struct {
	applyFixture
	t     *testing.T
	store *decidedStore
	lock  paths.Options
}

func newInstallation(t *testing.T) *installation {
	t.Helper()
	return &installation{
		applyFixture: newApplyFixture(t),
		t:            t,
		store:        &decidedStore{Store: NewFileStore(recordPath(t))},
		lock:         paths.Options{RuntimeDir: t.TempDir()},
	}
}

// boot runs members on a Host of their own, as the process of the build called version does: under
// the instance lock, with a Machine of its own as the update guard. It returns once the Host is ready
// or has stopped.
func (i *installation) boot(version string, members ...host.Service) *daemontest.Daemon {
	i.t.Helper()
	logger, _ := textLogger()
	m, err := New(i.store, version, WithLogger(logger), WithSupervisorCheck("", supervised))
	if err != nil {
		i.t.Fatalf("New: %v", err)
	}
	return daemontest.Start(i.t, daemontest.Config{
		Services: members,
		Options:  []host.Option{host.WithLogger(logger)},
		Configure: func(h *host.Host) {
			daemon.UseUpdateGuard(h, m)
			daemon.UseInstanceLock(h, i.cfg.Identity, i.lock)
		},
	})
}

// install boots oldVersion with a member that applies the release, and fails the test unless the
// process ends asking for a restart with the update pending.
func (i *installation) install() {
	i.t.Helper()
	m, _ := newApplyMachine(i.t, i.store)
	d := i.boot(oldVersion, host.NewService("update", func(ctx context.Context, report func(host.Status)) error {
		report(host.Running())
		return m.Apply(ctx, i.cfg, i.sel)
	}))
	<-d.Done()
	if err := d.Err(); !daemon.RestartRequested(err) {
		i.t.Fatalf("Run of the installing process = %v, want a requested restart", err)
	}
	i.wantRecord(StatusPending, 0)
	i.wantLockFree()
}

// wantRecord fails the test unless the record has status after attempts boots of the new build.
func (i *installation) wantRecord(status Status, attempts int) {
	i.t.Helper()
	if rec := load(i.t, i.store); rec.Status != status || rec.BootAttempts != attempts {
		i.t.Errorf("record = %v after %d boots, want %v after %d", rec.Status, rec.BootAttempts, status, attempts)
	}
}

// lockHeld reports whether an instance holds the lock.
func (i *installation) lockHeld() bool {
	in, err := daemon.AcquireInstance(i.cfg.Identity, i.lock)
	if err == nil {
		in.Release()
	}
	return errors.Is(err, daemon.ErrAlreadyRunning)
}

func (i *installation) wantLockFree() {
	i.t.Helper()
	if i.lockHeld() {
		i.t.Error("the instance lock is held once Run has returned, want it released")
	}
}

// observedMember is a daemontest.Service that calls onStart and onStop, when set, first in its Start
// and Stop.
type observedMember struct {
	*daemontest.Service
	onStart, onStop func()
}

func (m observedMember) Start(ctx context.Context) error {
	if m.onStart != nil {
		m.onStart()
	}
	return m.Service.Start(ctx)
}

func (m observedMember) Stop(ctx context.Context) error {
	if m.onStop != nil {
		m.onStop()
	}
	return m.Service.Stop(ctx)
}

func TestABuildThatNeverGetsReadyIsRolledBackAfterItsBootAttempts(t *testing.T) {
	i := newInstallation(t)
	i.install()

	// Each boot is counted before a member starts, and none is confirmed.
	broken := errors.New("broken build")
	for attempt := 1; attempt <= defaultMaxBootAttempts; attempt++ {
		started := false
		d := i.boot(newVersion, observedMember{
			Service: daemontest.NewService(t, "worker", daemontest.FailStart(broken)),
			onStart: func() {
				started = true
				i.wantRecord(StatusPending, attempt)
				if !i.lockHeld() {
					t.Error("the instance lock is free as a member starts, want it held")
				}
			},
		})
		<-d.Done()
		if err := d.Err(); !errors.Is(err, broken) || daemon.RestartRequested(err) {
			t.Fatalf("Run of boot %d = %v, want the start failure and no requested restart", attempt, err)
		}
		if !started {
			t.Fatalf("boot %d started no member", attempt)
		}
		i.wantRecord(StatusPending, attempt)
		i.wantLockFree()
	}

	// The next boot restores the binary, then records it, both under the lock.
	var beforeRecord []byte
	var heldBeforeRecord bool
	i.store.decided = func(rec Record) {
		if rec.Status == StatusRolledBack {
			beforeRecord, heldBeforeRecord = readBytes(t, i.exe), i.lockHeld()
		}
	}
	worker := daemontest.NewService(t, "worker")
	d := i.boot(newVersion, worker)
	<-d.Done()
	i.store.decided = nil
	if err := d.Err(); !daemon.RestartRequested(err) {
		t.Fatalf("Run of the boot that rolls back = %v, want a requested restart", err)
	}
	if got := worker.Calls(); len(got) != 0 {
		t.Errorf("Calls of the member = %v in the boot that rolls back, want none", got)
	}
	if string(beforeRecord) != "old" {
		t.Errorf("executable holds %.64q before the rollback is recorded, want the previous binary", beforeRecord)
	}
	if !heldBeforeRecord {
		t.Error("the instance lock is free before the rollback is recorded, want it held")
	}
	i.wantRecord(StatusRolledBack, defaultMaxBootAttempts+1)
	i.wantLockFree()

	// The restored build runs, and its Confirm leaves the settled record alone.
	d = i.boot(oldVersion, daemontest.NewService(t, "worker"))
	if err := d.Stop(); err != nil {
		t.Errorf("Run of the restored build = %v, want nil", err)
	}
	i.wantRecord(StatusRolledBack, defaultMaxBootAttempts+1)
}

func TestABuildThatGetsReadyIsConfirmedAndKeepsTheLockUntilItsMembersStopped(t *testing.T) {
	i := newInstallation(t)
	i.install()

	heldAtStop := false
	d := i.boot(newVersion, observedMember{
		Service: daemontest.NewService(t, "worker"),
		onStart: func() { i.wantRecord(StatusPending, 1) },
		onStop:  func() { heldAtStop = i.lockHeld() },
	})
	if err := d.Stop(); err != nil {
		t.Fatalf("Run of the new build = %v, want nil", err)
	}

	i.wantRecord(StatusConfirmed, 1)
	if _, err := os.Stat(i.exe + ".old"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stat of the backup = %v, want it removed", err)
	}
	if got, want := readBytes(t, i.exe), updatetest.ReleaseExecutable(t, newVersion); !bytes.Equal(got, want) {
		t.Errorf("executable holds %.64q, want the release's binary", got)
	}
	if !heldAtStop {
		t.Error("the instance lock is free as a member stops, want it held")
	}
	i.wantLockFree()
}

func TestASecondInstanceCountsNoBootAttempt(t *testing.T) {
	i := newInstallation(t)
	i.install()

	in, err := daemon.AcquireInstance(i.cfg.Identity, i.lock)
	if err != nil {
		t.Fatalf("AcquireInstance: %v", err)
	}
	defer in.Release()

	worker := daemontest.NewService(t, "worker")
	d := i.boot(newVersion, worker)
	<-d.Done()
	if err := d.Err(); !errors.Is(err, daemon.ErrAlreadyRunning) {
		t.Errorf("Run = %v, want ErrAlreadyRunning", err)
	}
	if got := worker.Calls(); len(got) != 0 {
		t.Errorf("Calls of the member = %v, want none", got)
	}
	i.wantRecord(StatusPending, 0)
}

func TestABuildWhoseWorkFailsIsRolledBackAfterItsBootAttempts(t *testing.T) {
	broken := errors.New("broken build")
	for name, run := range map[string]func(context.Context, func(host.Status)) error{
		"at once": func(context.Context, func(host.Status)) error { return broken },
		"after a delay": func(context.Context, func(host.Status)) error {
			time.Sleep(20 * time.Millisecond)
			return broken
		},
		"with a panic": func(context.Context, func(host.Status)) error { panic(broken) },
		"after waiting": func(_ context.Context, report func(host.Status)) error {
			report(host.Waiting("the database is down"))
			time.Sleep(20 * time.Millisecond)
			return broken
		},
	} {
		t.Run(name, func(t *testing.T) {
			i := newInstallation(t)
			i.install()
			for attempt := 1; attempt <= defaultMaxBootAttempts; attempt++ {
				d := i.boot(newVersion, host.NewService("worker", run))
				<-d.Done()
				if err := d.Err(); !errors.Is(err, broken) {
					t.Fatalf("Run of boot %d = %v, want the failure of the member", attempt, err)
				}
				i.wantRecord(StatusPending, attempt)
			}
			d := i.boot(newVersion, host.NewService("worker", run))
			<-d.Done()
			if err := d.Err(); !daemon.RestartRequested(err) {
				t.Fatalf("Run of the boot that rolls back = %v, want a requested restart", err)
			}
			i.wantRecord(StatusRolledBack, defaultMaxBootAttempts+1)
			if got := readBytes(t, i.exe); string(got) != "old" {
				t.Errorf("executable holds %.64q, want the previous binary", got)
			}
		})
	}
}

// confirmWatcher is a member that closes confirmed once the update guard has tried to confirm.
type confirmWatcher struct {
	host.Service
	confirmed chan struct{}
}

func (w confirmWatcher) Observe(_ context.Context, e host.Event) {
	if e.Kind == host.EventUpdateConfirmed {
		close(w.confirmed)
	}
}

func TestABuildIsConfirmedOnceItsWorkRuns(t *testing.T) {
	for name, waits := range map[string]bool{"at once": false, "after waiting": true} {
		t.Run(name, func(t *testing.T) {
			i := newInstallation(t)
			i.install()
			up, confirmed := make(chan struct{}), make(chan struct{})
			d := i.boot(newVersion, confirmWatcher{host.NewService("worker", func(ctx context.Context, report func(host.Status)) error {
				if waits {
					report(host.Waiting("the database is down"))
					<-up
				}
				report(host.Running())
				<-ctx.Done()
				return nil
			}), confirmed})
			if waits {
				i.wantRecord(StatusPending, 1)
			}
			close(up)
			select {
			case <-confirmed:
			case <-time.After(10 * time.Second):
				t.Fatal("the update is still pending, want it confirmed while the build runs")
			}
			if err := d.Stop(); err != nil {
				t.Errorf("Run = %v, want nil", err)
			}
			i.wantRecord(StatusConfirmed, 1)
		})
	}
}

func TestABuildStoppedWhileItWaitsUsesUpNoBootAttempt(t *testing.T) {
	i := newInstallation(t)
	i.install()
	for range defaultMaxBootAttempts + 2 {
		d := i.boot(newVersion, host.NewService("worker", func(ctx context.Context, report func(host.Status)) error {
			report(host.Waiting("the database is down"))
			<-ctx.Done()
			return ctx.Err()
		}))
		i.wantRecord(StatusPending, 1)
		var held bool
		i.store.decided = func(Record) { held = i.lockHeld() }
		if err := d.Stop(); err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
		i.store.decided = nil
		if !held {
			t.Error("the instance lock is free as the attempt is taken back, want it held")
		}
		i.wantRecord(StatusPending, 0)
		i.wantLockFree()
	}
}
