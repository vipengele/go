package memstore_test

import (
	"errors"
	"testing"
	"time"

	agent "go.vipengele.org/ai/agent/core"
	"go.vipengele.org/ai/agent/core/clocktest"
	"go.vipengele.org/ai/agent/core/memstore"
	"go.vipengele.org/ai/agent/core/storetest"
)

func TestStore(t *testing.T) {
	storetest.Run(t, func(_ *testing.T, c agent.Clock) agent.Store { return memstore.New(c) })
}

const lease = time.Minute

func newStore() (*memstore.Store, *clocktest.Manual) {
	clk := clocktest.NewManual(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	return memstore.New(clk), clk
}

func admit(t *testing.T, s *memstore.Store, session, message string) agent.Admitted {
	t.Helper()
	a, err := s.Admit(t.Context(), session, agent.Input{Message: message, Payload: []byte(message)}, agent.Reject, lease, lease)
	if err != nil {
		t.Fatalf("Admit(%q, %q): %v", session, message, err)
	}
	return a
}

// TestLapsedFenceIsStale checks that a Claim stops being current at its expiry, before any Admit
// takes the Turn over, and that the Turn then resumes under a new fence.
func TestLapsedFenceIsStale(t *testing.T) {
	s, clk := newStore()
	f := admit(t, s, "s", "m1").Fence
	clk.Advance(lease)

	if err := s.Commit(t.Context(), f, agent.Round{Entries: []agent.Entry{{Kind: agent.KindRound}}}); !errors.Is(err, agent.ErrStaleFence) {
		t.Errorf("Commit at the expiry: %v, want ErrStaleFence", err)
	}
	if _, err := s.Renew(t.Context(), f, lease); !errors.Is(err, agent.ErrStaleFence) {
		t.Errorf("Renew at the expiry: %v, want ErrStaleFence", err)
	}
	if err := s.Abort(t.Context(), f); !errors.Is(err, agent.ErrStaleFence) {
		t.Errorf("Abort at the expiry: %v, want ErrStaleFence", err)
	}
	if entries, err := s.Load(t.Context(), "s", 0); err != nil || len(entries) != 1 {
		t.Errorf("Load = %d entries, %v; want the Input alone", len(entries), err)
	}
	if a := admit(t, s, "s", "m1"); a.Admission != agent.Resumed {
		t.Errorf("Admit at the expiry = %v, want Resumed", a.Admission)
	}
}

// TestAbandonedTurnReplaysEmpty checks that the message id of an abandoned Turn starts no second
// Turn and appends nothing, while the session is held and once it is free.
func TestAbandonedTurnReplaysEmpty(t *testing.T) {
	s, _ := newStore()
	if err := s.Abort(t.Context(), admit(t, s, "s", "m1").Fence); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	f := admit(t, s, "s", "m2").Fence
	before, err := s.Load(t.Context(), "s", 0)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	wantReplayed := func(when string) {
		t.Helper()
		if a := admit(t, s, "s", "m1"); a.Admission != agent.Replayed || a.Outgoing != nil {
			t.Errorf("Admit of the abandoned id, session %s = %v with %v; want Replayed with nothing", when, a.Admission, a.Outgoing)
		}
	}
	wantReplayed("held")
	if err := s.Abort(t.Context(), f); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	wantReplayed("free")
	if after, err := s.Load(t.Context(), "s", 0); err != nil || len(after) != len(before) {
		t.Errorf("Load = %d entries, %v; want the %d before", len(after), err, len(before))
	}
}
