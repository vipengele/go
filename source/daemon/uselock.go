package daemon

import (
	"context"
	"sync"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/host"
)

// The Orders of the companions of a Host. The service manager of Windows and the instance lock come
// before everything else, in the order they are added. systemd is told nothing by a process that
// may not run, so its companion starts after the lock is held, and the Order between the two is for
// a check that needs the lock and decides whether the process runs at all.
const (
	orderWindowsService = host.OrderFirst
	orderInstanceLock   = host.OrderFirst
	orderSystemd        = host.OrderFirst + 2
)

// UseInstanceLock adds to h a Companion, called "instance-lock", that holds the instance lock of the
// tool id, as AcquireInstance takes it with opts, while the other members run. It is called once for
// a Host.
//
// The lock is taken before any member without host.OrderFirst starts, and released once they have
// all stopped or, at the end of the grace period, been abandoned. Members with host.OrderFirst start
// in the order added: call UseInstanceLock before adding any of them, but after UseWindowsService.
//
// A lock that cannot be taken is a start failure: no later member starts, and the error of Host.Run
// matches ErrAlreadyRunning, as an *AlreadyRunningError, while another instance holds the lock.
func UseInstanceLock(h *host.Host, id spec.Identity, opts paths.Options) {
	h.Add(&lockCompanion{Service: idle("instance-lock"), id: id, opts: opts})
}

// idle returns a Service called name that does nothing until it is stopped.
func idle(name string) host.Service {
	return host.NewService(name, func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	})
}

// lockCompanion is the Companion UseInstanceLock adds.
type lockCompanion struct {
	host.Service
	id   spec.Identity
	opts paths.Options

	// mu guards the fields below. instance is the lock held, nil until Start took it.
	mu       sync.Mutex
	instance *Instance
	stopped  bool
}

// Companion returns true.
func (*lockCompanion) Companion() bool { return true }

// Order returns orderInstanceLock.
func (*lockCompanion) Order() int { return orderInstanceLock }

// Start takes the lock. It takes none once Stop was called, which may overtake it.
func (l *lockCompanion) Start(ctx context.Context) error {
	if err := l.acquire(); err != nil {
		return err
	}
	return l.Service.Start(ctx)
}

func (l *lockCompanion) acquire() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return nil
	}
	in, err := AcquireInstance(l.id, l.opts)
	if err != nil {
		return err
	}
	l.instance = in
	return nil
}

// Stop releases the lock, if it is held.
func (l *lockCompanion) Stop(ctx context.Context) error {
	l.mu.Lock()
	l.stopped = true
	if l.instance != nil {
		l.instance.Release()
	}
	l.mu.Unlock()
	return l.Service.Stop(ctx)
}
