package storetest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	agent "go.vipengele.org/ai/agent/core"
	"go.vipengele.org/ai/agent/core/storetest"
)

// recorder is an agent.Store that records the operation of every call and answers each with a
// fixed result and errInner.
type recorder struct {
	calls []storetest.Op
}

var errInner = errors.New("inner answer")

func (r *recorder) Admit(context.Context, string, agent.Input, agent.BusyPolicy, time.Duration, time.Duration) (agent.Admitted, error) {
	r.calls = append(r.calls, storetest.OpAdmit)
	return agent.Admitted{Admission: agent.Claimed}, errInner
}

func (r *recorder) Renew(context.Context, agent.Fence, time.Duration) (agent.Renewed, error) {
	r.calls = append(r.calls, storetest.OpRenew)
	return agent.Renewed{Expires: time.Unix(1, 0)}, errInner
}

func (r *recorder) Commit(context.Context, agent.Fence, agent.Round) error {
	r.calls = append(r.calls, storetest.OpCommit)
	return errInner
}

func (r *recorder) Acknowledge(context.Context, agent.TurnID, agent.Acknowledgement) error {
	r.calls = append(r.calls, storetest.OpAcknowledge)
	return errInner
}

func (r *recorder) Abort(context.Context, agent.Fence) error {
	r.calls = append(r.calls, storetest.OpAbort)
	return errInner
}

func (r *recorder) Load(context.Context, string, int64) ([]agent.Entry, error) {
	r.calls = append(r.calls, storetest.OpLoad)
	return []agent.Entry{{Sequence: 1}}, errInner
}

// call makes the call of op on s and returns its error and whether its result is the recorder's.
func call(ctx context.Context, s agent.Store, op storetest.Op) (bool, error) {
	switch op {
	case storetest.OpAdmit:
		a, err := s.Admit(ctx, "s", agent.Input{}, agent.Reject, time.Minute, time.Minute)
		return a.Admission == agent.Claimed, err
	case storetest.OpRenew:
		r, err := s.Renew(ctx, agent.Fence{}, time.Minute)
		return !r.Expires.IsZero(), err
	case storetest.OpCommit:
		err := s.Commit(ctx, agent.Fence{}, agent.Round{})
		return errors.Is(err, errInner), err
	case storetest.OpAcknowledge:
		err := s.Acknowledge(ctx, agent.TurnID{}, agent.Acknowledgement{})
		return errors.Is(err, errInner), err
	case storetest.OpAbort:
		err := s.Abort(ctx, agent.Fence{})
		return errors.Is(err, errInner), err
	case storetest.OpLoad:
		e, err := s.Load(ctx, "s", 0)
		return len(e) == 1, err
	}
	panic("unknown op " + op)
}

func allOps() []storetest.Op {
	return []storetest.Op{
		storetest.OpAdmit, storetest.OpRenew, storetest.OpCommit,
		storetest.OpAcknowledge, storetest.OpAbort, storetest.OpLoad,
	}
}

func TestFaultAppliesTheNthCallAndReturnsTheError(t *testing.T) {
	t.Parallel()
	for _, op := range allOps() {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			injected := fmt.Errorf("injected: %w", agent.ErrOutcomeUnknown)
			rec := &recorder{}
			s := storetest.Fault(rec, op, 2, injected)

			for i := 1; i <= 3; i++ {
				passed, err := call(t.Context(), s, op)
				if i == 2 {
					if !errors.Is(err, agent.ErrOutcomeUnknown) || passed {
						t.Errorf("call %d = %v, inner result %v; want the injected error alone", i, err, passed)
					}
					continue
				}
				if !errors.Is(err, errInner) || !passed {
					t.Errorf("call %d = %v, inner result %v; want the inner answer", i, err, passed)
				}
			}
			if want := []storetest.Op{op, op, op}; !slices.Equal(rec.calls, want) {
				t.Errorf("inner calls = %v, want %v", rec.calls, want)
			}
		})
	}
}

func TestFaultPassesOtherOperationsThrough(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s := storetest.Fault(rec, storetest.OpCommit, 0, agent.ErrOutcomeUnknown)
	for _, op := range allOps() {
		if op == storetest.OpCommit {
			continue
		}
		if passed, err := call(t.Context(), s, op); !errors.Is(err, errInner) || !passed {
			t.Errorf("%s = %v, inner result %v; want the inner answer", op, err, passed)
		}
	}
	if len(rec.calls) != len(allOps())-1 {
		t.Errorf("inner calls = %v, want one per operation but Commit", rec.calls)
	}
}

func TestFaultOfZeroFaultsEveryCall(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s := storetest.Fault(rec, storetest.OpAbort, 0, agent.ErrOutcomeUnknown)
	for i := range 3 {
		if _, err := call(t.Context(), s, storetest.OpAbort); !errors.Is(err, agent.ErrOutcomeUnknown) {
			t.Errorf("call %d = %v, want ErrOutcomeUnknown", i+1, err)
		}
	}
	if len(rec.calls) != 3 {
		t.Errorf("inner calls = %v, want 3 Aborts", rec.calls)
	}
}
