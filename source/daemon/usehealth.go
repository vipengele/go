package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"go.vipengele.org/host"
	"go.vipengele.org/httpserver/health"
)

// HealthChecker is the optional method through which a member of a Host reports whether it can
// serve. UseHealth registers CheckHealth of every member that has it, those of Groups included, as a
// Readiness check named after the member.
//
// The check calls CheckHealth only while the member is running, a waiting one (host.Waiting)
// included: its Start has returned nil, Done has not closed and the Host is not stopping. At any other time the check fails without calling
// it, so CheckHealth never sees a member that is starting, has exited or is being stopped. The one
// exception: the check of a member that is a host.Task and completed passes, without calling
// CheckHealth, until the Host stops.
// CheckHealth runs concurrently with the member's own work and with other calls of itself, and
// ctx is cancelled when the check's timeout expires.
//
// /status serves the text of the error as it is. A panic in CheckHealth fails the check with a
// *host.PanicError.
type HealthChecker interface {
	// CheckHealth returns nil when the member can serve and an error saying why otherwise.
	CheckHealth(ctx context.Context) error
}

// UseHealth adds to h a Companion, called "health", that reports how h runs in health. It is called
// once for a Host, before Run or in a Configure step.
//
//   - supervisor.live, a Liveness check, passes from the start of the first member until the
//     Companion is stopped, after the other members but those of UseInstanceLock, UseReload,
//     UseUpdateGuard and UseWindowsService. An isolated panic does not fail it.
//   - supervisor.ready, a Readiness check, passes from host.EventReady until h stops, while no
//     member has failed, an isolated panic included, exited, or is waiting (host.Waiting), whose reason
//     it then gives and /status serves as it is. A host.Task that completed keeps it passing.
//   - Each member that is a HealthChecker, in a Group or not, gets a Readiness check named after it,
//     which calls CheckHealth only while the member runs and h is not stopping. The check of a
//     host.Task that completed passes without calling it, until h stops.
//
// The first two are registered at once, so both fail before Run. Those of the members are registered
// as the Companion starts and, for members added later, before the first of their batch starts. A
// check health rejects, such as one whose name is taken, is a failure of the Companion, as is a nil
// health: a start failure, or, for members added later, an exit that stops h.
//
// With UseSystemd, the watchdog pings only while every Liveness check of health passes.
func UseHealth(h *host.Host, health *health.Health) { h.Add(newHealthCompanion(h, health)) }

// healthCompanion is the Companion UseHealth adds. The embedded Service runs watch.
type healthCompanion struct {
	host.Service
	h      *host.Host
	health *health.Health

	// err is why supervisor.live and supervisor.ready are not registered, for Start to return.
	err error

	// rejected receives the error of a registration that failed once Start had returned.
	rejected chan error

	// mu guards the fields below.
	mu    sync.Mutex
	phase runPhase

	// starting and started count, by name, the members whose Start was called and has returned nil,
	// and failed holds the names of those that failed. Members of different Groups may share a name.
	starting map[string]int
	started  map[string]int
	failed   map[string]bool

	// registers is set once Start registers checks, and registered counts them by name.
	registers  bool
	registered map[string]int
}

func newHealthCompanion(h *host.Host, registry *health.Health) *healthCompanion {
	c := &healthCompanion{
		h:          h,
		health:     registry,
		rejected:   make(chan error, 1),
		starting:   make(map[string]int),
		started:    make(map[string]int),
		failed:     make(map[string]bool),
		registered: make(map[string]int),
	}
	c.Service = host.NewService("health", c.watch)
	if registry == nil {
		c.err = errors.New("daemon: nil health")
		return c
	}
	c.err = registry.AddAll(supervisorChecks(c.live, c.ready)...)
	return c
}

// Companion returns true.
func (*healthCompanion) Companion() bool { return true }

// Order returns orderHealth.
func (*healthCompanion) Order() int { return orderHealth }

// Start registers the checks of the members.
func (c *healthCompanion) Start(ctx context.Context) error {
	if c.err != nil {
		return c.err
	}
	c.mu.Lock()
	c.registers = true
	err := c.register()
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return c.Service.Start(ctx)
}

// watch is the run of the Companion: it exits when a registration is rejected.
func (c *healthCompanion) watch(ctx context.Context, report func(host.Status)) error {
	report(host.Running())
	select {
	case err := <-c.rejected:
		return err
	case <-ctx.Done():
		return nil
	}
}

// register registers the checks of the HealthCheckers among the members that have none. The caller
// holds mu.
func (c *healthCompanion) register() error {
	var checks []health.NamedCheck
	seen := make(map[string]int)
	for _, m := range c.h.Members() {
		hc, ok := m.(HealthChecker)
		if !ok {
			continue
		}
		name := m.Name()
		seen[name]++
		// A second member of a name is a second check of it, for the Health to reject.
		if seen[name] > c.registered[name] {
			if t, ok := m.(host.Task); ok {
				hc = taskChecker{t, hc}
			}
			checks = append(checks, memberCheck(name, func() error {
				f := c.feed(m)
				c.keepCompleted(f, m)
				return f.running(name)
			}, hc))
		}
	}
	if err := c.health.AddAll(checks...); err != nil {
		return err
	}
	for _, check := range checks {
		c.registered[check.Name]++
	}
	return nil
}

// Observe follows the run. The Host does not wait for Stop once the grace period is spent, so the
// end of liveness is the event of this Companion being stopped.
func (c *healthCompanion) Observe(_ context.Context, e host.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch e.Kind {
	case host.EventMemberStarting:
		if c.phase == phaseIdle {
			c.phase = phaseStarting
		}
		c.starting[e.Member]++
		if !c.registers {
			return
		}
		if err := c.register(); err != nil {
			select {
			case c.rejected <- err:
			default: // one is enough to exit with
			}
		}
	case host.EventMemberStarted:
		c.started[e.Member]++
	case host.EventMemberFailed:
		c.failed[e.Member] = true
	case host.EventReady:
		c.phase = phaseRunning
	case host.EventStopping:
		c.phase = phaseStopping
		if c.starting[c.Name()] == 0 {
			// This Companion was never started, as when the instance lock is held, and so is never stopped.
			c.phase = phaseStopped
		}
	case host.EventMemberStopping:
		if e.Member != c.Name() {
			return
		}
		// A member of a Group may have the name too, and is stopped first.
		c.starting[e.Member]--
		if c.starting[e.Member] == 0 {
			c.phase = phaseStopped
		}
	}
}

// live is the supervisor.live check.
func (c *healthCompanion) live() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return (&feed{phase: c.phase}).live()
}

// ready is the supervisor.ready check.
func (c *healthCompanion) ready() error {
	members := c.h.Members()
	f := c.feed(members...)
	c.keepCompleted(f, members...)
	if err := f.ready(); err != nil {
		return err
	}
	for _, m := range c.h.Status() {
		if m.Status.State == host.StateWaiting {
			return fmt.Errorf("daemon: runner %q is waiting: %s", m.Name, m.Status.Reason)
		}
	}
	return nil
}

// keepCompleted has f, the feed of members, take each Task that completed as running. A Task that
// exited with an error stays exited, including before the Host has dealt with the exit.
func (c *healthCompanion) keepCompleted(f *feed, members ...host.Service) {
	for i, m := range members {
		t, ok := m.(host.Task)
		// Completes and Err are read only of a member that has started.
		if !ok || f.members[i].phase != memberRunning || !t.Completes() {
			continue
		}
		if closed(f.members[i].done) && t.Err() != nil {
			continue
		}
		f.members[i].done = nil
	}
}

// taskChecker is the HealthChecker of a member that is a Task: one that completed has nothing left
// to check.
type taskChecker struct {
	task host.Task
	HealthChecker
}

// CheckHealth is called only once the Task has started.
func (c taskChecker) CheckHealth(ctx context.Context) error {
	if closed(c.task.Done()) && c.task.Completes() {
		return nil
	}
	return c.HealthChecker.CheckHealth(ctx)
}

// feed returns the state of the run as a feed of members. A member that failed is taken as isolated,
// since any failure but an isolated panic stops the Host at once.
func (c *healthCompanion) feed(members ...host.Service) *feed {
	named := make(map[string]int)
	for _, m := range c.h.Members() {
		named[m.Name()]++
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	f := &feed{phase: c.phase, index: make(map[string]int)}
	for i, m := range members {
		name := m.Name()
		r := memberFeed{name: name}
		switch {
		case c.starting[name] == 0:
		case c.started[name] < named[name]:
			// An event names a member only, so of members that share a name none is taken as started before
			// all are.
			r.phase = memberStarting
		case c.failed[name]:
			r.phase = memberIsolated
		default:
			r.phase, r.done = memberRunning, m.Done()
		}
		f.members = append(f.members, r)
		f.index[name] = i
	}
	return f
}
