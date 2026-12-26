package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"go.vipengele.org/cli/spec/version"
	"go.vipengele.org/daemon"
	"go.vipengele.org/daemon/internal/urlredact"
	"go.vipengele.org/host"
	"go.vipengele.org/update"
)

// The messages a check logs.
const (
	msgDevelopmentBuild = "self-update disabled: the running build is not a release version"
	msgPendingSkipped   = "self-update check skipped: an update is pending"
	msgNoRelease        = "self-update found no release"
	msgUpToDate         = "self-update found no newer release"
	msgAvailable        = "update available"
	msgRetryLater       = "self-update not installed: the release failed before and is retried later"
	msgBeginPending     = "self-update not installed: another update is pending"
	msgCheckFailed      = "self-update check failed"
	msgApplyFailed      = "self-update install failed"
	msgRestorePending   = "self-update install failed and the previous binary was not restored; the update stays pending for the next boot"
)

var (
	_ update.BackupGuard   = (*Machine)(nil)
	_ host.Service         = (*Service[struct{}])(nil)
	_ daemon.Reloader[int] = (*Service[int])(nil)
)

// Service is the host.Service that keeps a daemon's binary up to date, and the daemon.Reloader[T]
// that applies the Settings a reloaded configuration of type T carries. NewService builds it.
//
// Each check, once the jitter of the binary's path and then each Interval has passed:
//
//   - With an update pending in the Machine, logs it at Info and does nothing else.
//   - Asks the Source for the latest release of the Channel. No release (update.ErrNoRelease), or
//     none newer than the running version, is logged at Debug.
//   - With AutoApply off, logs "update available" at Info and downloads nothing.
//   - With AutoApply on and the release rolled back by Boot or MarkFailed, installs it again only at
//     the first check once a wait since the rollback has passed: 1 day after the first such failed
//     round, then 2 and 4 days, and 7 days after every later one. A check within the wait logs the
//     release at Warn, with the reason the record holds under "reason", redacted as Reporter does, and
//     the end of the wait under "retry_at". A retry whose install fails and is abandoned is recorded rolled back too: it counts
//     no round, but the wait starts again from it. The wait holds back neither another
//     release nor Machine.Apply and Machine.Begin.
//   - With AutoApply on otherwise, applies the release with Machine.Apply. Once the staged binary
//     has passed every check and before the executable is swapped, the Machine records the update
//     pending, from the running version to the release, with the target and its backup; when another
//     update is pending by then, the install is skipped and logged at Info. A successful install
//     keeps the backup for the Machine's rollback and ends the Service with the error of
//     Machine.Apply, which matches daemon.ErrRestartRequired; the post-update hooks and the
//     supervisor check of Machine.Apply log through the Machine's logger.
//   - An install that fails after the pending record was written is abandoned by Machine.Apply, so
//     a later check may retry it, the next one unless a failed round makes it wait, and logged at
//     Warn with any failure of the abandon joined on, unless it failed with an *update.RestoreError:
//     the executable may then hold no binary, the record stays pending for the next boot to judge,
//     and the failure is logged at Warn with the backup under "backup".
//
// Every other failure, a refusal by Apply included, is logged at Warn and the next check is
// scheduled as usual; a check ended by its timeout or by Stop is logged at Debug with the context's
// cause, and the scheduler reports a timeout itself.
//
// A check that panics is logged at Error and ends the Service with a *host.PanicError; no further
// check runs.
//
// The text of an error or panic of a check or an install logged under "err" has the query and fragment of
// the URL of a *url.Error, and each other message of the chain that may hold a URL credential or
// the response body of an *update.StatusError, replaced by "[redacted]"; a status code is kept.
// errors.Is and errors.As on the logged error still see the original chain, the body included.
//
// A build whose running version is not a release version checks nothing: Start logs that at Info
// and schedules no check, and the Service then runs until Stop.
type Service[T any] struct {
	sched      *scheduler
	check      *cycle
	settingsOf func(T) Settings
	release    bool
	version    string

	// idleDone closes when Stop ends a Service that schedules no check, under mu with idleStarted
	// and idleStopped.
	idleDone    chan struct{}
	mu          sync.Mutex
	idleStarted bool
	idleStopped bool
}

// Name returns the Service's name, "selfupdate" unless WithName set another.
func (s *Service[T]) Name() string { return s.sched.Name() }

// Start schedules the first check and returns, or, for a build that is not a release version,
// logs that no check runs and returns. It returns an error when the Service was already started,
// and one wrapping context.Canceled when Stop came first.
func (s *Service[T]) Start(ctx context.Context) error {
	if s.release {
		return s.sched.Start(ctx)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idleStarted {
		return fmt.Errorf("selfupdate: %q: %w", s.sched.name, errServiceStarted)
	}
	s.idleStarted = true
	if s.idleStopped {
		return s.sched.stoppedBeforeStart()
	}
	s.sched.logger.LogAttrs(ctx, slog.LevelInfo, msgDevelopmentBuild,
		slog.String("service", s.sched.name), slog.String("version", s.version))

	return nil
}

// Done is closed once the Service has ended: after Stop, or after a check that installed an update
// or panicked.
func (s *Service[T]) Done() <-chan struct{} {
	if s.release {
		return s.sched.Done()
	}
	return s.idleDone
}

// Err returns, once Done is closed, the error of the check that ended the Service: one matching
// daemon.ErrRestartRequired, or a *host.PanicError. It is nil for a Service Stop ended.
func (s *Service[T]) Err() error {
	if s.release {
		return s.sched.Err()
	}
	return nil
}

// Stop cancels the next check and the context of a check in flight, and waits for that check to
// return, or for ctx to be done, whose error it then returns. Stop before Start returns nil.
func (s *Service[T]) Stop(ctx context.Context) error {
	if s.release {
		return s.sched.Stop(ctx)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idleStarted && !s.idleStopped {
		close(s.idleDone)
	}
	s.idleStopped = true

	return nil
}

// Reload applies the Settings settingsOf takes from cfg: AutoApply at once, and a new valid
// Interval to the next check that is waiting. An invalid Interval is logged and the current one
// kept. Reload never returns an error.
func (s *Service[T]) Reload(ctx context.Context, cfg T) error {
	s.sched.reload(ctx, s.settingsOf(cfg))
	return nil
}

// cycle is one check of a Service, over the Config of the binary and the Machine that records its
// updates. sched is the scheduler that calls it, which holds its logger and the current Settings.
type cycle struct {
	cfg     update.Config
	machine *Machine
	sched   *scheduler
	// install is the installFunc the Machine's Apply runs.
	install installFunc
}

// run checks for a newer release and, when AutoApply is on, installs it, as Service describes. It
// returns an error wrapping daemon.ErrRestartRequired after an install, and nil otherwise.
func (c *cycle) run(ctx context.Context) error {
	serviceAttr := slog.String("service", c.sched.name)
	currentAttr := slog.String("version", c.cfg.Version)

	rec, err := c.machine.State(ctx)
	if err != nil {
		c.fail(ctx, msgCheckFailed, err, serviceAttr)
		return nil
	}
	if rec.Status == StatusPending {
		c.log(ctx, slog.LevelInfo, msgPendingSkipped, serviceAttr, currentAttr,
			slog.String("pending_version", rec.ToVersion))
		return nil
	}

	r, err := c.cfg.Resolved()
	if err != nil {
		c.fail(ctx, msgCheckFailed, err, serviceAttr)
		return nil
	}

	rel, err := r.Source.Latest(ctx, r.Channel)
	switch {
	case errors.Is(err, update.ErrNoRelease):
		c.log(ctx, slog.LevelDebug, msgNoRelease, serviceAttr, currentAttr, slog.String("channel", r.Channel.String()))
		return nil
	case err != nil:
		c.fail(ctx, msgCheckFailed, err, serviceAttr)
		return nil
	}

	latestAttr := slog.String("latest", rel.Tag)
	if !version.Newer(r.Version, rel.Tag) {
		c.log(ctx, slog.LevelDebug, msgUpToDate, serviceAttr, currentAttr, latestAttr)
		return nil
	}
	if !c.sched.autoApply() {
		c.log(ctx, slog.LevelInfo, msgAvailable, serviceAttr, currentAttr, latestAttr)
		return nil
	}

	if retryAt, waits := rec.retryAt(c.machine.clock.Now()); waits && sameVersion(rec.ToVersion, rel.Tag) {
		c.log(ctx, slog.LevelWarn, msgRetryLater, serviceAttr, currentAttr, latestAttr,
			slog.String("reason", urlredact.Text(rec.Reason)), slog.Time("retry_at", retryAt))
		return nil
	}

	sel, err := r.Select(rel)
	if err != nil {
		c.fail(ctx, msgApplyFailed, err, serviceAttr, latestAttr)
		return nil
	}

	err = c.machine.apply(ctx, r, sel, c.install)

	var restoreErr *update.RestoreError
	switch {
	case daemon.RestartRequested(err):
		return err
	case errors.Is(err, ErrUpdatePending):
		c.log(ctx, slog.LevelInfo, msgBeginPending, serviceAttr, currentAttr, latestAttr)
	case errors.As(err, &restoreErr):
		c.fail(ctx, msgRestorePending, err, serviceAttr, latestAttr, slog.String("backup", restoreErr.Backup))
	default:
		c.fail(ctx, msgApplyFailed, err, serviceAttr, latestAttr)
	}

	return nil
}

// fail logs err with msg: at Warn, or at Debug with the context's cause once ctx has ended, by the
// check's timeout or by Stop, which the scheduler handles.
func (c *cycle) fail(ctx context.Context, msg string, err error, attrs ...slog.Attr) {
	level := slog.LevelWarn
	attrs = append(attrs, slog.Any("err", urlredact.Error(err)))
	if ctx.Err() != nil {
		level = slog.LevelDebug
		attrs = append(attrs, slog.Any("cause", context.Cause(ctx)))
	}
	c.log(ctx, level, msg, attrs...)
}

// log logs msg at level through the scheduler's logger.
func (c *cycle) log(ctx context.Context, level slog.Level, msg string, attrs ...slog.Attr) {
	c.sched.logger.LogAttrs(ctx, level, msg, attrs...)
}
