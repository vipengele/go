package daemon

import (
	"context"
	"errors"
	"fmt"

	"go.vipengele.org/daemon/internal/urlredact"
	"go.vipengele.org/httpserver/health"
)

// supervisorChecks returns the checks supervisor.live and supervisor.ready.
func supervisorChecks(live, ready func() error) []health.NamedCheck {
	return []health.NamedCheck{
		{Name: "supervisor.live", Check: func(context.Context) error { return live() }, Kinds: []health.Kind{health.Liveness}},
		{Name: "supervisor.ready", Check: func(context.Context) error { return ready() }, Kinds: []health.Kind{health.Readiness}},
	}
}

// memberCheck returns the Readiness check called name of hc, a member of a Host. It calls
// CheckHealth only while running returns nil.
func memberCheck(name string, running func() error, hc HealthChecker) health.NamedCheck {
	return health.NamedCheck{
		Name: name,
		Check: func(ctx context.Context) error {
			if err := running(); err != nil {
				return err
			}
			// /status serves the text of the error. A panic is recovered here, since health would
			// serve its value as written.
			return urlredact.Error(guard(name, func() error { return hc.CheckHealth(ctx) }).err)
		},
		Kinds: []health.Kind{health.Readiness},
	}
}

// runPhase is how far a Host's run has got, as the health checks see it.
type runPhase int

const (
	// phaseIdle is a run in which no member has started.
	phaseIdle runPhase = iota
	// phaseStarting is the start phase.
	phaseStarting
	// phaseRunning is host.EventReady reached and shutdown not begun.
	phaseRunning
	// phaseStopping is shutdown begun and the health Companion not stopped.
	phaseStopping
	// phaseStopped is the health Companion stopped.
	phaseStopped
)

// memberPhase is how far one member has got, as the health checks see it.
type memberPhase int

const (
	// memberIdle is a member whose Start has not been called.
	memberIdle memberPhase = iota
	// memberStarting is a member whose Start has been called and has not returned nil. A Start
	// that fails leaves the member in this phase: shutdown begins next, and from then on the checks
	// report the phase of the run, not of the member.
	memberStarting
	// memberRunning is a member whose Start returned nil. It stays in this phase when it exits:
	// exitPhase reads a closed Done as memberExited.
	memberRunning
	// memberExited is a running member whose Done has closed. Only exitPhase reports it.
	memberExited
	// memberIsolated is a member whose panic exit was isolated under PanicIsolate.
	memberIsolated
)

// String describes the phase for a failing check.
func (p memberPhase) String() string {
	switch p {
	case memberIdle:
		return "not started"
	case memberStarting:
		return "starting"
	case memberRunning:
		return "running"
	case memberExited:
		return "exited"
	default:
		return "exited with a panic and is isolated"
	}
}

// feed is the state of a run that one health check reads, as it was when the feed was built.
type feed struct {
	phase   runPhase
	members []memberFeed
	index   map[string]int
}

// memberFeed is one member in a feed. done is the member's Done, set while it is running.
type memberFeed struct {
	name  string
	phase memberPhase
	done  <-chan struct{}
}

// live is the supervisor.live check: it passes from the beginning of the start phase until the
// health Companion is stopped, an isolated panic included.
func (f *feed) live() error {
	switch f.phase {
	case phaseIdle:
		return errors.New("daemon: supervisor has not started")
	case phaseStopped:
		return errors.New("daemon: supervisor has stopped")
	default:
		return nil
	}
}

// ready is the supervisor.ready check: it passes from host.EventReady while no member
// has failed or exited and shutdown has not begun. A member whose Done has closed counts as
// exited.
func (f *feed) ready() error {
	switch f.phase {
	case phaseIdle:
		return errors.New("daemon: supervisor has not started")
	case phaseStarting:
		for _, r := range f.members {
			if r.phase == memberStarting {
				return fmt.Errorf("daemon: supervisor is starting runner %q", r.name)
			}
		}
		return errors.New("daemon: supervisor is starting")
	case phaseStopping:
		return errors.New("daemon: supervisor is stopping")
	case phaseStopped:
		return errors.New("daemon: supervisor has stopped")
	}
	for _, r := range f.members {
		if r.phase != memberRunning || closed(r.done) {
			return fmt.Errorf("daemon: runner %q %v", r.name, r.exitPhase())
		}
	}
	return nil
}

// running returns nil when the member called name is running and shutdown has not begun, and an
// error saying why it is not otherwise.
func (f *feed) running(name string) error {
	switch f.phase {
	case phaseStopping:
		return fmt.Errorf("daemon: runner %q is not running: supervisor is stopping", name)
	case phaseStopped:
		return fmt.Errorf("daemon: runner %q is not running: supervisor has stopped", name)
	}
	r := f.members[f.index[name]]
	if r.phase != memberRunning || closed(r.done) {
		return fmt.Errorf("daemon: runner %q is not running: %v", name, r.exitPhase())
	}
	return nil
}

// exitPhase is the phase of r, taking a running member whose Done has closed as exited.
func (r memberFeed) exitPhase() memberPhase {
	if r.phase == memberRunning && closed(r.done) {
		return memberExited
	}
	return r.phase
}

// closed reports whether done has closed. A nil done never closes.
func closed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}
