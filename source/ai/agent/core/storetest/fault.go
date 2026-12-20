package storetest

import (
	"context"
	"sync"
	"time"

	agent "go.vipengele.org/ai/agent/core"
)

// Op names an operation of agent.Store.
type Op string

// The operations of agent.Store.
const (
	OpAdmit       Op = "Admit"
	OpRenew       Op = "Renew"
	OpCommit      Op = "Commit"
	OpAcknowledge Op = "Acknowledge"
	OpAbort       Op = "Abort"
	OpLoad        Op = "Load"
)

// Fault returns a Store that passes every call to store, and on the nth call of op, counting from
// 1, returns err in place of store's answer, after store has handled the call, whether it applied
// or refused it. nth 0 faults every call of op. The fault models an answer lost after either
// outcome, so err should wrap agent.ErrOutcomeUnknown; the faulted call returns the zero result
// with err. A test that wants a lost answer for a landed write faults a call the Store accepts and
// checks what happened with Load.
func Fault(store agent.Store, op Op, nth int, err error) agent.Store {
	return &fault{store: store, op: op, nth: nth, err: err}
}

type fault struct {
	store agent.Store
	op    Op
	nth   int
	err   error

	mu    sync.Mutex
	calls int // calls of op so far
}

// hit counts a call of op and reports whether it is the one to fault.
func (f *fault) hit(op Op) bool {
	if op != f.op {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.nth == 0 || f.calls == f.nth
}

// Admit implements agent.Store.
func (f *fault) Admit(ctx context.Context, session string, input agent.Input, policy agent.BusyPolicy, lease, deliveryLease time.Duration) (agent.Admitted, error) {
	a, err := f.store.Admit(ctx, session, input, policy, lease, deliveryLease)
	if f.hit(OpAdmit) {
		return agent.Admitted{}, f.err
	}
	return a, err
}

// Renew implements agent.Store.
func (f *fault) Renew(ctx context.Context, fence agent.Fence, lease time.Duration) (agent.Renewed, error) {
	r, err := f.store.Renew(ctx, fence, lease)
	if f.hit(OpRenew) {
		return agent.Renewed{}, f.err
	}
	return r, err
}

// Commit implements agent.Store.
func (f *fault) Commit(ctx context.Context, fence agent.Fence, round agent.Round) error {
	err := f.store.Commit(ctx, fence, round)
	if f.hit(OpCommit) {
		return f.err
	}
	return err
}

// Acknowledge implements agent.Store.
func (f *fault) Acknowledge(ctx context.Context, turn agent.TurnID, ack agent.Acknowledgement) error {
	err := f.store.Acknowledge(ctx, turn, ack)
	if f.hit(OpAcknowledge) {
		return f.err
	}
	return err
}

// Abort implements agent.Store.
func (f *fault) Abort(ctx context.Context, fence agent.Fence) error {
	err := f.store.Abort(ctx, fence)
	if f.hit(OpAbort) {
		return f.err
	}
	return err
}

// Load implements agent.Store.
func (f *fault) Load(ctx context.Context, session string, after int64) ([]agent.Entry, error) {
	entries, err := f.store.Load(ctx, session, after)
	if f.hit(OpLoad) {
		return nil, f.err
	}
	return entries, err
}
