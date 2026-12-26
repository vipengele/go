package daemon

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/daemon/internal/urlredact"
	"go.vipengele.org/host"
)

// The messages of the records of UseLifecycleLog.
const (
	msgMemberStarted      = "member started"
	msgMemberStopped      = "member stopped"
	msgMemberStartFailed  = "member start failed"
	msgMemberExited       = "member exited"
	msgMemberPanicked     = "member panicked"
	msgMemberStopTimedOut = "member stop timed out"
	msgMemberStopFailed   = "member stop failed"
)

// orderLifecycleLog starts the Companion of UseLifecycleLog early, and after the members with
// host.OrderFirst, so that UseWindowsService and UseInstanceLock keep their places.
const orderLifecycleLog = host.OrderFirst + 1

// UseLifecycleLog adds to h a Companion, called "lifecycle-log", that writes through h.Logger what
// happens to the members of h, those of Groups and every companion, itself included. A Host writes
// no such record by itself. It is called once for a Host, before Run or in a Configure step. As an
// Observer it gets the events of members that start before it, too.
//
// Each record names its member under "member" and is written with the context of its event:
//
//   - "member started" and "member stopped", at Info. A member that never started, or whose exit
//     failed before its Stop, gets no "member stopped"; one whose Stop failed gets it when it has
//     exited all the same.
//   - "member start failed", at Error, a start timeout included.
//   - "member exited", at Error, for a failure of a member that has started, before its Stop.
//   - "member stop timed out", at Warn, for a failure from the call of a member's Stop that is a
//     host.ErrStopTimeout.
//   - "member stop failed", at Error, for any other failure from then on: a Stop that returns an
//     error, an exit that is not a success and a Start that returns late with an error.
//   - "member panicked", at Error, in place of any of the failures when it carries a *host.PanicError.
//
// A failure carries its error under "err", with the messages that may hold a URL credential withheld as
// urlredact.Error says.
// A failure in a Group is reported for the member and again for each Group around it, and each is
// written. The events of a reload and of the update guard are left to UseReload and UseUpdateGuard,
// which log them.
func UseLifecycleLog(h *host.Host) {
	h.Add(&lifecycleLogCompanion{Service: idle("lifecycle-log"), h: h, members: make(map[lifecycleKey]lifecycle)})
}

// lifecycleLogCompanion is the Companion UseLifecycleLog adds.
type lifecycleLogCompanion struct {
	host.Service
	h *host.Host

	// mu guards members, since the Groups of a Host give their events concurrently.
	mu      sync.Mutex
	members map[lifecycleKey]lifecycle
}

// lifecycleKey identifies a member across its events: node is the ID of the execution context of
// the Group or Host that holds it, within which alone a name is unique.
type lifecycleKey struct{ node, name string }

// lifecycle is what the events of a member have said so far. started holds from its start until an
// exit that fails, and stopping from the call of its Stop.
type lifecycle struct{ started, stopping bool }

// Companion returns true.
func (*lifecycleLogCompanion) Companion() bool { return true }

// Order returns orderLifecycleLog.
func (*lifecycleLogCompanion) Order() int { return orderLifecycleLog }

// Observe writes the record of e, if it has one.
func (c *lifecycleLogCompanion) Observe(ctx context.Context, e host.Event) {
	level, msg := c.record(lifecycleKey{execctx.ID(ctx), e.Member}, e)
	if msg == "" {
		return
	}
	attrs := []slog.Attr{slog.String("member", e.Member)}
	if e.Err != nil {
		attrs = append(attrs, slog.Any("err", urlredact.Error(e.Err)))
	}
	c.h.Logger().LogAttrs(ctx, level, msg, attrs...)
}

// record notes e for the member of key and returns the level and message of its record, the
// message empty when it has none.
func (c *lifecycleLogCompanion) record(key lifecycleKey, e host.Event) (level slog.Level, msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.members[key]
	defer func() { c.members[key] = m }()

	switch e.Kind {
	case host.EventMemberStarted:
		m.started = true
		return slog.LevelInfo, msgMemberStarted
	case host.EventMemberStopping:
		m.stopping = true
	case host.EventMemberStopped:
		if m.started {
			return slog.LevelInfo, msgMemberStopped
		}
	case host.EventMemberFailed:
		level, msg = slog.LevelError, msgMemberExited
		switch {
		case m.stopping && errors.Is(e.Err, host.ErrStopTimeout):
			level, msg = slog.LevelWarn, msgMemberStopTimedOut
		case m.stopping:
			msg = msgMemberStopFailed
		case !m.started || errors.Is(e.Err, host.ErrStartTimeout):
			// The start timeout may pass once the last Start has returned, leaving its member running.
			msg = msgMemberStartFailed
		default:
			m.started = false
		}
		if errors.As(e.Err, new(*host.PanicError)) {
			level, msg = slog.LevelError, msgMemberPanicked
		}
		return level, msg
	}
	return level, msg
}
