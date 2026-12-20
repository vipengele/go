// Package storetest is the conformance suite of an agent.Store. An adapter's test calls Run with a
// factory, and the suite checks that the adapter keeps the Store contract: one Turn at a time per
// session, fenced and atomic writes, replay of a completed Turn, the delivery lease and an
// append-only log that returns every payload byte for byte.
//
// Time comes from a clocktest.Manual that each case moves itself, so the suite never sleeps.
// Fault wraps a Store so that a chosen call applies and still reports an unknown outcome.
package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agent "go.vipengele.org/ai/agent/core"
	"go.vipengele.org/ai/agent/core/clocktest"
)

// Run runs every case of the suite against the Store newStore returns. newStore is called once
// per case with a fresh clock, which the Store reads every expiry from, and returns an empty
// Store; the cases use session names unique to the case, so the factory may return a Store
// sharing storage with another case's.
func Run(t *testing.T, newStore func(t *testing.T, clock agent.Clock) agent.Store) {
	t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	for _, c := range cases() {
		t.Run(c.name, func(t *testing.T) {
			runCase(t, t.Context(), t.Name(), c.run, func(clock agent.Clock) agent.Store { return newStore(t, clock) })
		})
	}
}

// tb is the part of *testing.T a case reports through.
type tb interface {
	Helper()
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// testCase is one case of the suite.
type testCase struct {
	name string
	run  func(*env)
}

func cases() []testCase {
	return []testCase{
		{"AdmitClaims", testAdmitClaims},
		{"AdmitReplaysCompletedTurn", testAdmitReplaysCompletedTurn},
		{"AdmitReportsTurnInProgress", testAdmitReportsTurnInProgress},
		{"BusyRejects", testBusyRejects},
		{"ExpiredClaimResumes", testExpiredClaimResumes},
		{"ExpiredTurnAbandoned", testExpiredTurnAbandoned},
		{"AbandonedTurnReplaysEmpty", testAbandonedTurnReplaysEmpty},
		{"AbortReleasesClaim", testAbortReleasesClaim},
		{"RenewExtendsClaim", testRenewExtendsClaim},
		{"StaleFenceRefused", testStaleFenceRefused},
		{"LapsedFenceRefused", testLapsedFenceRefused},
		{"RoundCommitsAtomically", testRoundCommitsAtomically},
		{"FinalCommitAwaitsAcknowledgement", testFinalCommitAwaitsAcknowledgement},
		{"DeliveryLeaseEnds", testDeliveryLeaseEnds},
		{"LateAcknowledge", testLateAcknowledge},
		{"AcknowledgeUnknown", testAcknowledgeUnknown},
		{"Load", testLoad},
		{"PayloadBytes", testPayloadBytes},
		{"ConcurrentAdmitSameMessage", testConcurrentAdmitSameMessage},
		{"ConcurrentAdmitDifferentMessages", testConcurrentAdmitDifferentMessages},
		{"CommitRacesTakeover", testCommitRacesTakeover},
	}
}

// runCase runs run, reporting through t, against the Store newStore returns for a fresh clock.
// name prefixes every session the case creates.
func runCase(t tb, ctx context.Context, name string, run func(*env), newStore func(clock agent.Clock) agent.Store) {
	clk := clocktest.NewManual(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	run(&env{
		t:   t,
		ctx: ctx,
		s:   newStore(clk),
		clk: clk,
		id:  strings.ReplaceAll(name, "/", "."),
	})
}

// The leases every case uses. testLapsedFenceRefused sets the clock exactly on a Claim's expiry,
// where its fence is already stale; every other case moves the clock a second off an expiry.
const (
	lease         = time.Minute
	deliveryLease = 5 * time.Minute
	past          = time.Second
)

// concurrency is how many goroutines a concurrent case runs at once.
const concurrency = 16

// env is the state of one case.
type env struct {
	t   tb
	ctx context.Context
	s   agent.Store
	clk *clocktest.Manual
	id  string // prefix of every session the case creates
	n   int    // sessions handed out
}

// session returns a session name no other case or call uses.
func (e *env) session() string {
	e.n++
	return fmt.Sprintf("%s.session%d", e.id, e.n)
}

func input(message string) agent.Input {
	return agent.Input{Message: message, Payload: []byte("input " + message)}
}

func (e *env) admit(session, message string) (agent.Admitted, error) {
	return e.s.Admit(e.ctx, session, input(message), agent.Reject, lease, deliveryLease)
}

// admitAs admits message, which has to be answered with want and no error.
func (e *env) admitAs(session, message string, want agent.Admission) agent.Admitted {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	a, err := e.admit(session, message)
	if err != nil || a.Admission != want {
		e.t.Fatalf("Admit(%q, %q) = %v, %v; want admission %v", session, message, a.Admission, err, want)
	}
	if want == agent.Claimed || want == agent.Resumed {
		if a.Fence.Turn != (agent.TurnID{Session: session, Message: message}) {
			e.t.Errorf("Admit(%q, %q) fence names %+v", session, message, a.Fence.Turn)
		}
		if want := e.clk.Now().Add(lease); !a.Expires.Equal(want) {
			e.t.Errorf("Admit(%q, %q) expires %v, want %v", session, message, a.Expires, want)
		}
	}
	return a
}

func (e *env) claim(session, message string) agent.Fence {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	return e.admitAs(session, message, agent.Claimed).Fence
}

// wantBusy checks that admitting message is rejected as busy, held by holder, and records nothing.
func (e *env) wantBusy(session, message, holder string) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	before := e.load(session)
	a, err := e.admit(session, message)
	var busy *agent.BusyError
	switch {
	case !errors.Is(err, agent.ErrBusy) || !errors.As(err, &busy):
		e.t.Errorf("Admit(%q, %q) = %v, %v; want a *BusyError matching ErrBusy", session, message, a.Admission, err)
	case busy.Session != session || busy.Message != holder:
		e.t.Errorf("BusyError names session %q, message %q; want %q, %q", busy.Session, busy.Message, session, holder)
	}
	e.unchanged("busy Admit", session, before)
}

func (e *env) commit(fence agent.Fence, round agent.Round) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	if err := e.s.Commit(e.ctx, fence, round); err != nil {
		e.t.Fatalf("Commit(%+v): %v", fence, err)
	}
}

func (e *env) acknowledge(turn agent.TurnID) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	e.acknowledgeWith(turn, ack(turn))
}

func (e *env) acknowledgeWith(turn agent.TurnID, a agent.Acknowledgement) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	if err := e.s.Acknowledge(e.ctx, turn, a); err != nil {
		e.t.Fatalf("Acknowledge(%+v): %v", turn, err)
	}
}

// load returns the whole log of session and checks that its sequences strictly increase.
func (e *env) load(session string) []agent.Entry {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	entries, err := e.s.Load(e.ctx, session, 0)
	if err != nil {
		e.t.Fatalf("Load(%q): %v", session, err)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].Sequence <= entries[i-1].Sequence {
			e.t.Errorf("Load(%q): sequence %d follows %d", session, entries[i].Sequence, entries[i-1].Sequence)
		}
	}
	return entries
}

// wantLog checks that the log of session is entries of these kinds, payloads, message ids and
// outcomes, in order.
func (e *env) wantLog(session string, want ...agent.Entry) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	got := e.load(session)
	if !sameEntries(got, want) {
		e.t.Errorf("log of %q:\n got %s\nwant %s", session, describe(got), describe(want))
	}
}

// unchanged checks that the log of session still reads before.
func (e *env) unchanged(what, session string, before []agent.Entry) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	if after := e.load(session); !sameEntries(after, before) || !sameSequences(after, before) {
		e.t.Errorf("%s changed the log of %q:\n got %s\nwant %s", what, session, describe(after), describe(before))
	}
}

func (e *env) wantErr(what string, err, target error) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	if !errors.Is(err, target) {
		e.t.Errorf("%s: error = %v, want %v", what, err, target)
	}
}

// sameEntries reports whether a and b hold the same kinds, payloads, message ids and outcomes in
// order, whatever their sequences. The payload of an abandoned entry is the Store's own and is not
// compared.
func sameEntries(a, b []agent.Entry) bool {
	return slices.EqualFunc(a, b, func(x, y agent.Entry) bool {
		return x.Kind == y.Kind && x.Message == y.Message && x.Outcome == y.Outcome &&
			(x.Kind == agent.KindAbandoned || bytes.Equal(x.Payload, y.Payload))
	})
}

func sameSequences(a, b []agent.Entry) bool {
	return slices.EqualFunc(a, b, func(x, y agent.Entry) bool { return x.Sequence == y.Sequence })
}

func describe(entries []agent.Entry) string {
	parts := make([]string, len(entries))
	for i, en := range entries {
		parts[i] = fmt.Sprintf("%s(%q)", en.Kind, en.Payload)
		if en.Message != "" || en.Outcome != "" {
			parts[i] = fmt.Sprintf("%s(%q, %q, %q)", en.Kind, en.Payload, en.Message, en.Outcome)
		}
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func entry(kind agent.Kind, payload string) agent.Entry {
	return agent.Entry{Kind: kind, Payload: []byte(payload)}
}

func inputEntry(message string) agent.Entry {
	return agent.Entry{Kind: agent.KindInput, Payload: input(message).Payload}
}

// round is a Round of one entry continuing the Turn.
func round(tag string) agent.Round {
	return agent.Round{Entries: []agent.Entry{entry(agent.KindRound, "round "+tag)}}
}

// finalRound is a last Round of one entry, two outgoing messages and a turn record.
func finalRound(tag string) agent.Round {
	return agent.Round{
		Entries: []agent.Entry{entry(agent.KindRound, "final "+tag)},
		Final: &agent.Final{
			Outgoing: []agent.Outgoing{
				{ID: "out1 " + tag, Payload: []byte("outgoing 1 " + tag)},
				{ID: "out2 " + tag, Payload: []byte("outgoing 2 " + tag)},
			},
			Record: []byte("record " + tag),
		},
	}
}

// finalEntries are the entries a Commit of finalRound(tag) appends.
func finalEntries(tag string) []agent.Entry {
	return []agent.Entry{
		entry(agent.KindRound, "final "+tag),
		entry(agent.KindRound, "outgoing 1 "+tag),
		entry(agent.KindRound, "outgoing 2 "+tag),
		entry(agent.KindTurn, "record "+tag),
	}
}

func ack(turn agent.TurnID) agent.Acknowledgement {
	return agent.Acknowledgement{Outcome: agent.Delivered, Payload: []byte("ack " + turn.Message)}
}

// ackEntry is the entry acknowledge appends for the Turn of message.
func ackEntry(message string) agent.Entry {
	return agent.Entry{Kind: agent.KindAcknowledgement, Payload: []byte("ack " + message), Message: message, Outcome: agent.Delivered}
}

// joined joins entries and groups of entries into one expected log.
func joined(parts ...any) []agent.Entry {
	var out []agent.Entry
	for _, p := range parts {
		switch p := p.(type) {
		case agent.Entry:
			out = append(out, p)
		case []agent.Entry:
			out = append(out, p...)
		default:
			panic(fmt.Sprintf("storetest: joined of %T", p))
		}
	}
	return out
}

func testAdmitClaims(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	e.wantLog(s, inputEntry("m1"))

	// Sessions are independent: a second one is claimed while the first is held.
	s2 := e.session()
	f2 := e.claim(s2, "m1")
	e.wantLog(s2, inputEntry("m1"))

	e.commit(f, round("a"))
	e.commit(f2, round("b"))
	e.wantLog(s, inputEntry("m1"), entry(agent.KindRound, "round a"))
	e.wantLog(s2, inputEntry("m1"), entry(agent.KindRound, "round b"))
}

func wantOutgoing(e *env, got []agent.Outgoing, tag string) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	want := finalRound(tag).Final.Outgoing
	if !slices.EqualFunc(got, want, func(x, y agent.Outgoing) bool {
		return x.ID == y.ID && bytes.Equal(x.Payload, y.Payload)
	}) {
		e.t.Errorf("replayed outgoing = %+v, want %+v", got, want)
	}
}

func testAdmitReplaysCompletedTurn(e *env) {
	// A Turn completed by its Acknowledgement.
	s := e.session()
	f := e.claim(s, "m1")
	e.commit(f, round("a"))
	e.commit(f, finalRound("a"))
	e.acknowledge(f.Turn)
	e.wantLog(s, joined(inputEntry("m1"), entry(agent.KindRound, "round a"), finalEntries("a"), ackEntry("m1"))...)
	before := e.load(s)
	a := e.admitAs(s, "m1", agent.Replayed)
	wantOutgoing(e, a.Outgoing, "a")
	e.unchanged("replayed Admit", s, before)

	// A Turn completed by the end of its delivery lease, replayed again after another Turn ran.
	s2 := e.session()
	f2 := e.claim(s2, "m1")
	e.commit(f2, finalRound("b"))
	e.clk.Advance(deliveryLease + past)
	before = e.load(s2)
	wantOutgoing(e, e.admitAs(s2, "m1", agent.Replayed).Outgoing, "b")
	e.unchanged("replayed Admit", s2, before)

	e.claim(s2, "m2")
	wantOutgoing(e, e.admitAs(s2, "m1", agent.Replayed).Outgoing, "b")
}

func testAdmitReportsTurnInProgress(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	before := e.load(s)
	e.admitAs(s, "m1", agent.InProgress)
	e.unchanged("in-progress Admit", s, before)

	// Still running after a commit, and still awaiting acknowledgement after the final one.
	e.commit(f, round("a"))
	e.admitAs(s, "m1", agent.InProgress)
	e.commit(f, finalRound("a"))
	before = e.load(s)
	e.admitAs(s, "m1", agent.InProgress)
	e.unchanged("in-progress Admit", s, before)

	// A delivery lease that is not yet over keeps the Turn in progress.
	e.clk.Advance(deliveryLease - past)
	e.admitAs(s, "m1", agent.InProgress)
	e.unchanged("in-progress Admit", s, before)
}

func testBusyRejects(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	e.wantBusy(s, "m2", "m1")

	// A Claim that has not yet expired keeps the session held.
	e.clk.Advance(lease - past)
	e.wantBusy(s, "m3", "m1")

	// The rejected message ids left no Turn: m1 still commits, and m2 is busy again, not resumed.
	e.commit(f, round("a"))
	e.wantBusy(s, "m2", "m1")
	e.wantLog(s, inputEntry("m1"), entry(agent.KindRound, "round a"))
}

func testExpiredClaimResumes(e *env) {
	s := e.session()
	old := e.claim(s, "m1")
	e.commit(old, round("a"))
	e.clk.Advance(lease + past)

	before := e.load(s)
	resumed := e.admitAs(s, "m1", agent.Resumed).Fence
	if resumed.Token == old.Token {
		e.t.Errorf("resumed fence token %d equals the expired one", resumed.Token)
	}
	e.unchanged("resuming Admit", s, before)

	e.wantErr("Commit with the expired fence", e.s.Commit(e.ctx, old, round("old")), agent.ErrStaleFence)
	e.admitAs(s, "m1", agent.InProgress)
	e.wantBusy(s, "m2", "m1")
	e.commit(resumed, round("b"))
	e.wantLog(s, inputEntry("m1"), entry(agent.KindRound, "round a"), entry(agent.KindRound, "round b"))
}

func testExpiredTurnAbandoned(e *env) {
	s := e.session()
	old := e.claim(s, "m1")
	e.commit(old, round("a"))
	e.clk.Advance(lease + past)

	f := e.claim(s, "m2")
	entries := e.load(s)
	kinds := make([]agent.Kind, len(entries))
	for i, en := range entries {
		kinds[i] = en.Kind
	}
	want := []agent.Kind{agent.KindInput, agent.KindRound, agent.KindAbandoned, agent.KindInput}
	if !slices.Equal(kinds, want) {
		e.t.Fatalf("log kinds = %v, want %v", kinds, want)
	}
	if !bytes.Equal(entries[3].Payload, input("m2").Payload) {
		e.t.Errorf("last entry payload = %q, want the Input of m2", entries[3].Payload)
	}

	e.wantErr("Commit with the abandoned Turn's fence", e.s.Commit(e.ctx, old, round("old")), agent.ErrStaleFence)
	e.commit(f, round("b"))
	if got := e.load(s); len(got) != 5 || !sameEntries(got[:4], entries) || got[4].Kind != agent.KindRound {
		e.t.Errorf("log after commit = %s, want %s followed by the round", describe(got), describe(entries))
	}
}

// testAbandonedTurnReplaysEmpty checks that the message id of an abandoned Turn starts no second
// Turn and appends nothing, while the session is held and once it is free.
func testAbandonedTurnReplaysEmpty(e *env) {
	s := e.session()
	if err := e.s.Abort(e.ctx, e.claim(s, "m1")); err != nil {
		e.t.Fatalf("Abort: %v", err)
	}
	f := e.claim(s, "m2")
	before := e.load(s)

	wantReplayedEmpty := func(when string) {
		e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
		if a := e.admitAs(s, "m1", agent.Replayed); len(a.Outgoing) != 0 {
			e.t.Errorf("Admit of the abandoned id, session %s: Outgoing = %v, want none", when, a.Outgoing)
		}
	}
	wantReplayedEmpty("held")
	if err := e.s.Abort(e.ctx, f); err != nil {
		e.t.Fatalf("Abort: %v", err)
	}
	wantReplayedEmpty("free")
	e.unchanged("Admit of the abandoned id", s, before)
}

func testAbortReleasesClaim(e *env) {
	// The same message id resumes an aborted Turn under a new fence, before the Claim expires.
	s := e.session()
	old := e.claim(s, "m1")
	if err := e.s.Abort(e.ctx, old); err != nil {
		e.t.Fatalf("Abort: %v", err)
	}
	before := e.load(s)
	resumed := e.admitAs(s, "m1", agent.Resumed).Fence
	if resumed.Token == old.Token {
		e.t.Errorf("resumed fence token %d equals the aborted one", resumed.Token)
	}
	e.unchanged("resuming Admit", s, before)
	e.commit(resumed, round("a"))

	// Another message id finds the session free and abandons the aborted Turn.
	s2 := e.session()
	f := e.claim(s2, "m1")
	if err := e.s.Abort(e.ctx, f); err != nil {
		e.t.Fatalf("Abort: %v", err)
	}
	e.claim(s2, "m2")
	e.wantLog(s2, inputEntry("m1"), agent.Entry{Kind: agent.KindAbandoned}, inputEntry("m2"))
}

func testRenewExtendsClaim(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	e.clk.Advance(lease - past)
	r, err := e.s.Renew(e.ctx, f, lease)
	if err != nil {
		e.t.Fatalf("Renew: %v", err)
	}
	if want := e.clk.Now().Add(lease); !r.Expires.Equal(want) {
		e.t.Errorf("Renew expires %v, want %v", r.Expires, want)
	}

	// Past the first expiry but within the renewed one, the Claim still holds.
	e.clk.Advance(2 * past)
	e.wantBusy(s, "m2", "m1")
	e.admitAs(s, "m1", agent.InProgress)
	e.commit(f, round("a"))

	e.clk.Advance(lease)
	e.claim(s, "m2")
}

// fenceStaleOn checks that Commit, Renew and Abort all refuse fence and leave the log of its
// session as it is.
func (e *env) fenceStaleOn(what string, fence agent.Fence) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	before := e.load(fence.Turn.Session)
	e.wantErr(what+": Commit", e.s.Commit(e.ctx, fence, round("stale")), agent.ErrStaleFence)
	e.wantErr(what+": final Commit", e.s.Commit(e.ctx, fence, finalRound("stale")), agent.ErrStaleFence)
	_, err := e.s.Renew(e.ctx, fence, lease)
	e.wantErr(what+": Renew", err, agent.ErrStaleFence)
	e.wantErr(what+": Abort", e.s.Abort(e.ctx, fence), agent.ErrStaleFence)
	e.unchanged(what, fence.Turn.Session, before)
}

// testLapsedFenceRefused checks that a fence is stale from its Claim's expiry on, with no other
// Admit having taken the Turn over, and that repeating Admit resumes the Turn.
func testLapsedFenceRefused(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	e.clk.Advance(lease)
	e.fenceStaleOn("lapsed", f)
	e.admitAs(s, "m1", agent.Resumed)
}

func testStaleFenceRefused(e *env) {
	// Taken over by a resume of the same message id.
	s := e.session()
	old := e.claim(s, "m1")
	e.clk.Advance(lease + past)
	resumed := e.admitAs(s, "m1", agent.Resumed).Fence
	e.fenceStaleOn("taken over", old)
	e.commit(resumed, round("a"))

	// Taken over by another message id.
	s2 := e.session()
	old = e.claim(s2, "m1")
	e.clk.Advance(lease + past)
	e.claim(s2, "m2")
	e.fenceStaleOn("abandoned", old)

	// Aborted.
	s3 := e.session()
	f := e.claim(s3, "m1")
	if err := e.s.Abort(e.ctx, f); err != nil {
		e.t.Fatalf("Abort: %v", err)
	}
	e.fenceStaleOn("aborted", f)

	// Committed final, then acknowledged.
	s4 := e.session()
	f = e.claim(s4, "m1")
	e.commit(f, finalRound("a"))
	e.fenceStaleOn("committed final", f)
	e.acknowledge(f.Turn)
	e.fenceStaleOn("acknowledged", f)

	// Never granted: a token the Store did not hand out, and a Turn that does not exist.
	s5 := e.session()
	f = e.claim(s5, "m1")
	e.fenceStaleOn("wrong token", agent.Fence{Turn: f.Turn, Token: f.Token + 1000})
	e.fenceStaleOn("unknown turn", agent.Fence{Turn: agent.TurnID{Session: s5, Message: "nope"}, Token: f.Token})
	e.commit(f, round("a"))
}

func testRoundCommitsAtomically(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	// The Store assigns Sequence, and sets Message and Outcome on an acknowledgement alone, so it
	// ignores the ones a caller passes.
	r := agent.Round{Entries: []agent.Entry{
		{Sequence: 99, Kind: agent.KindRound, Payload: []byte("tool use"), Message: "m1", Outcome: agent.Failed},
		{Sequence: 99, Kind: agent.KindRound, Payload: []byte("tool result 1"), Message: "m1", Outcome: agent.Failed},
		{Sequence: 99, Kind: agent.KindRound, Payload: []byte("tool result 2"), Message: "m1", Outcome: agent.Failed},
		{Sequence: 99, Kind: agent.KindRound, Payload: []byte("tool result 3"), Message: "m1", Outcome: agent.Failed},
	}}
	written := []agent.Entry{
		entry(agent.KindRound, "tool use"), entry(agent.KindRound, "tool result 1"),
		entry(agent.KindRound, "tool result 2"), entry(agent.KindRound, "tool result 3"),
	}

	// Readers loading while the Round commits see none of its entries or all of them. Each reader
	// sends what it read wrong once it has loaded after the Commit returned. The Commit waits until
	// every reader has loaded once, so all of them are looping while it runs. A black-box suite
	// cannot force an interleaving, so this case finds a torn write only when a Load happens to
	// land inside it.
	var committed atomic.Bool
	var loaded sync.WaitGroup
	loaded.Add(concurrency)
	reports := make(chan []string, concurrency)
	for range concurrency {
		go func() {
			var torn []string
			var first sync.Once
			for {
				done := committed.Load()
				entries, err := e.s.Load(e.ctx, s, 0)
				first.Do(loaded.Done)
				if err != nil {
					reports <- append(torn, err.Error())
					return
				}
				if n := len(entries) - 1; n != 0 && n != len(r.Entries) {
					torn = append(torn, describe(entries))
				}
				if done {
					reports <- torn
					return
				}
			}
		}()
	}
	loaded.Wait()
	err := e.s.Commit(e.ctx, f, r)
	committed.Store(true)
	var torn []string
	for range concurrency {
		torn = append(torn, <-reports...)
	}
	if err != nil {
		e.t.Fatalf("Commit: %v", err)
	}
	if len(torn) > 0 {
		e.t.Errorf("Load during Commit read %s", strings.Join(torn, ", "))
	}

	entries := e.load(s)
	e.wantLog(s, joined(inputEntry("m1"), written)...)
	for i := 1; i < len(entries); i++ {
		if entries[i].Sequence == 99 {
			e.t.Errorf("entry %d kept the Sequence the caller passed", i)
		}
	}

	// A refused Round writes none of its entries.
	e.clk.Advance(lease + past)
	e.admitAs(s, "m1", agent.Resumed)
	e.unchanged("refused Commit", s, entries)
	e.wantErr("stale Commit", e.s.Commit(e.ctx, f, r), agent.ErrStaleFence)
	e.unchanged("refused Commit", s, entries)
}

func testFinalCommitAwaitsAcknowledgement(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	e.commit(f, round("a"))
	e.commit(f, finalRound("a"))
	e.wantLog(s, joined(inputEntry("m1"), entry(agent.KindRound, "round a"), finalEntries("a"))...)

	// The delivery lease holds the session for another message id until it is acknowledged.
	e.wantBusy(s, "m2", "m1")
	e.clk.Advance(deliveryLease - past)
	e.wantBusy(s, "m2", "m1")

	e.acknowledge(f.Turn)
	e.wantLog(s, joined(inputEntry("m1"), entry(agent.KindRound, "round a"), finalEntries("a"), ackEntry("m1"))...)

	// The acknowledged Turn is complete, so the next message id is claimed without abandoning it.
	e.claim(s, "m2")
	e.wantLog(s, joined(inputEntry("m1"), entry(agent.KindRound, "round a"), finalEntries("a"), ackEntry("m1"), inputEntry("m2"))...)
}

func testDeliveryLeaseEnds(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	// The delivery lease runs from the final Commit, not from Admit.
	e.clk.Advance(lease - past)
	e.commit(f, finalRound("a"))
	e.clk.Advance(deliveryLease - past)
	e.wantBusy(s, "m2", "m1")

	e.clk.Advance(2 * past)
	f2 := e.claim(s, "m2")
	e.commit(f2, round("b"))
	e.wantLog(s, joined(inputEntry("m1"), finalEntries("a"), inputEntry("m2"), entry(agent.KindRound, "round b"))...)
}

func testLateAcknowledge(e *env) {
	// After the delivery lease ended.
	s := e.session()
	f := e.claim(s, "m1")
	e.commit(f, finalRound("a"))
	e.clk.Advance(deliveryLease + past)
	e.acknowledge(f.Turn)
	e.wantLog(s, joined(inputEntry("m1"), finalEntries("a"), ackEntry("m1"))...)

	// After another Turn claimed the session, which keeps its Claim. The entry names the Turn and
	// the outcome, so a failure with no payload is told apart and tied to m1, not to m2.
	s2 := e.session()
	f = e.claim(s2, "m1")
	e.commit(f, finalRound("a"))
	e.clk.Advance(deliveryLease + past)
	f2 := e.claim(s2, "m2")
	e.acknowledgeWith(f.Turn, agent.Acknowledgement{Outcome: agent.Failed})
	e.commit(f2, round("b"))
	e.wantBusy(s2, "m3", "m2")
	failed := agent.Entry{Kind: agent.KindAcknowledgement, Message: "m1", Outcome: agent.Failed}
	e.wantLog(s2, joined(inputEntry("m1"), finalEntries("a"), inputEntry("m2"), failed, entry(agent.KindRound, "round b"))...)

	// A repeated Acknowledge returns nil and appends nothing.
	before := e.load(s2)
	e.acknowledge(f.Turn)
	e.unchanged("repeated Acknowledge", s2, before)
}

func testAcknowledgeUnknown(e *env) {
	s := e.session()
	f := e.claim(s, "m1")
	e.commit(f, round("a"))
	before := e.load(s)

	e.wantErr("Acknowledge of a running Turn", e.s.Acknowledge(e.ctx, f.Turn, ack(f.Turn)), agent.ErrUnknown)
	other := agent.TurnID{Session: s, Message: "nope"}
	e.wantErr("Acknowledge of an unknown Turn", e.s.Acknowledge(e.ctx, other, ack(other)), agent.ErrUnknown)
	e.unchanged("refused Acknowledge", s, before)

	missing := agent.TurnID{Session: e.session(), Message: "m1"}
	e.wantErr("Acknowledge in an unknown session", e.s.Acknowledge(e.ctx, missing, ack(missing)), agent.ErrUnknown)
	_, err := e.s.Load(e.ctx, missing.Session, 0)
	e.wantErr("Load of the session Acknowledge named", err, agent.ErrUnknown)

	// The running Turn is unaffected.
	e.commit(f, finalRound("a"))
	e.acknowledge(f.Turn)
}

func testLoad(e *env) {
	_, err := e.s.Load(e.ctx, e.session(), 0)
	e.wantErr("Load of an unknown session", err, agent.ErrUnknown)

	s := e.session()
	f := e.claim(s, "m1")
	e.commit(f, round("a"))
	e.commit(f, finalRound("a"))
	e.acknowledge(f.Turn)
	e.clk.Advance(lease + past)
	f2 := e.claim(s, "m2")
	if err := e.s.Abort(e.ctx, f2); err != nil {
		e.t.Fatalf("Abort: %v", err)
	}
	e.claim(s, "m3")
	want := joined(inputEntry("m1"), entry(agent.KindRound, "round a"), finalEntries("a"), ackEntry("m1"),
		inputEntry("m2"), agent.Entry{Kind: agent.KindAbandoned}, inputEntry("m3"))
	all := e.load(s)
	if !sameEntries(all, want) {
		e.t.Fatalf("log = %s, want %s", describe(all), describe(want))
	}
	if all[0].Sequence <= 0 {
		e.t.Errorf("first sequence = %d, want greater than 0, so that Load after 0 returns it", all[0].Sequence)
	}

	for i := range all {
		got, err := e.s.Load(e.ctx, s, all[i].Sequence)
		if err != nil {
			e.t.Fatalf("Load after %d: %v", all[i].Sequence, err)
		}
		if !sameEntries(got, all[i+1:]) || !sameSequences(got, all[i+1:]) {
			e.t.Errorf("Load after %d = %s, want %s", all[i].Sequence, describe(got), describe(all[i+1:]))
		}
	}
}

func testPayloadBytes(e *env) {
	// Bytes that are not text and not valid UTF-8, with a NUL inside.
	raw := func(tag byte) []byte { return []byte{0x00, 0xff, 0xfe, tag, 0x00, '\n', 0x80, 0xc3} }
	s := e.session()
	in := agent.Input{Message: "m1", Payload: raw(1)}
	a, err := e.s.Admit(e.ctx, s, in, agent.Reject, lease, deliveryLease)
	if err != nil || a.Admission != agent.Claimed {
		e.t.Fatalf("Admit = %v, %v; want Claimed", a.Admission, err)
	}
	r := agent.Round{
		Entries: []agent.Entry{{Kind: agent.KindRound, Payload: raw(2)}, {Kind: agent.KindRound}},
		Final: &agent.Final{
			Outgoing: []agent.Outgoing{{ID: "o1", Payload: raw(3)}},
			Record:   raw(4),
		},
	}
	e.commit(a.Fence, r)
	ackn := agent.Acknowledgement{Outcome: agent.Partial, Payload: raw(5)}
	if err := e.s.Acknowledge(e.ctx, a.Fence.Turn, ackn); err != nil {
		e.t.Fatalf("Acknowledge: %v", err)
	}
	want := []agent.Entry{
		{Kind: agent.KindInput, Payload: raw(1)},
		{Kind: agent.KindRound, Payload: raw(2)},
		{Kind: agent.KindRound},
		{Kind: agent.KindRound, Payload: raw(3)},
		{Kind: agent.KindTurn, Payload: raw(4)},
		{Kind: agent.KindAcknowledgement, Payload: raw(5), Message: "m1", Outcome: agent.Partial},
	}

	// Mutating what the caller wrote does not reach the Store.
	for _, p := range [][]byte{in.Payload, r.Entries[0].Payload, r.Final.Outgoing[0].Payload, r.Final.Record, ackn.Payload} {
		clear(p)
	}
	e.wantLog(s, want...)

	// Mutating what the Store returned does not reach it either.
	for _, en := range e.load(s) {
		clear(en.Payload)
	}
	e.wantLog(s, want...)

	replay := e.admitAs(s, "m1", agent.Replayed)
	if len(replay.Outgoing) != 1 || !bytes.Equal(replay.Outgoing[0].Payload, raw(3)) || replay.Outgoing[0].ID != "o1" {
		e.t.Fatalf("replayed outgoing = %+v, want o1 with its payload", replay.Outgoing)
	}
	clear(replay.Outgoing[0].Payload)
	replay = e.admitAs(s, "m1", agent.Replayed)
	if !bytes.Equal(replay.Outgoing[0].Payload, raw(3)) {
		e.t.Errorf("replayed outgoing payload after mutating an earlier replay = %q", replay.Outgoing[0].Payload)
	}
	e.wantLog(s, want...)
}

// race runs f concurrently n times, every call released at once, and waits for all of them.
func race(n int, f func(i int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start // [lydite:exclude_from_mutation][the gate only releases the calls together to raise contention; every interleaving it allows is possible without it, and each case accepts any interleaving]
			f(i)
		})
	}
	close(start)
	wg.Wait()
}

func testConcurrentAdmitSameMessage(e *env) {
	s := e.session()
	admitted := make([]agent.Admitted, concurrency)
	errs := make([]error, concurrency)
	race(concurrency, func(i int) { admitted[i], errs[i] = e.admit(s, "m1") })

	var winner *agent.Admitted
	for i := range admitted {
		switch {
		case errs[i] != nil:
			e.t.Errorf("Admit %d: %v", i, errs[i])
		case admitted[i].Admission == agent.Claimed:
			if winner != nil {
				e.t.Errorf("Admit %d also claimed the Turn", i)
			}
			winner = &admitted[i]
		case admitted[i].Admission != agent.InProgress:
			e.t.Errorf("Admit %d = %v, want Claimed or InProgress", i, admitted[i].Admission)
		}
	}
	if winner == nil {
		e.t.Fatalf("no Admit claimed the Turn")
	}
	e.wantLog(s, inputEntry("m1"))
	e.commit(winner.Fence, round("a"))
}

func testConcurrentAdmitDifferentMessages(e *env) {
	s := e.session()
	admitted := make([]agent.Admitted, concurrency)
	errs := make([]error, concurrency)
	race(concurrency, func(i int) { admitted[i], errs[i] = e.admit(s, fmt.Sprintf("m%d", i)) })

	winner := -1
	for i := range admitted {
		var busy *agent.BusyError
		switch {
		case errs[i] == nil && admitted[i].Admission == agent.Claimed:
			if winner >= 0 {
				e.t.Errorf("Admit %d also claimed the session, after Admit %d", i, winner)
			}
			winner = i
		case errs[i] == nil:
			e.t.Errorf("Admit %d = %v, want Claimed or ErrBusy", i, admitted[i].Admission)
		case !errors.Is(errs[i], agent.ErrBusy) || !errors.As(errs[i], &busy):
			e.t.Errorf("Admit %d: %v, want a *BusyError", i, errs[i])
		}
	}
	if winner < 0 {
		e.t.Fatalf("no Admit claimed the session")
	}
	for i, err := range errs {
		var busy *agent.BusyError
		if errors.As(err, &busy) && busy.Message != fmt.Sprintf("m%d", winner) {
			e.t.Errorf("Admit %d: BusyError names %q, want the winner m%d", i, busy.Message, winner)
		}
	}
	e.wantLog(s, inputEntry(fmt.Sprintf("m%d", winner)))
	e.commit(admitted[winner].Fence, round("a"))
}

// testCommitRacesTakeover races the final Commit of an expired Claim against the Admit of the same
// message id that resumes it. A fence is stale from its Claim's expiry, whether or not the Admit
// has taken the Claim over yet, so whatever the order the Commit is refused and writes nothing, and
// the Admit resumes the Turn.
func testCommitRacesTakeover(e *env) {
	const rounds = 32
	for n := range rounds {
		s := e.session()
		old := e.claim(s, "m1")
		e.clk.Advance(lease + past)

		var commitErr, admitErr error
		var a agent.Admitted
		calls := [2]func(){
			func() { commitErr = e.s.Commit(e.ctx, old, finalRound("old")) },
			func() { a, admitErr = e.admit(s, "m1") },
		}
		race(len(calls), func(i int) { calls[i]() })
		if admitErr != nil {
			e.t.Fatalf("round %d: Admit: %v", n, admitErr)
		}
		e.wantErr(fmt.Sprintf("round %d: Commit with the expired fence", n), commitErr, agent.ErrStaleFence)
		if a.Admission != agent.Resumed {
			e.t.Fatalf("round %d: Admit = %v, want Resumed", n, a.Admission)
		}
		e.wantLog(s, inputEntry("m1"))
		e.commit(a.Fence, finalRound("new"))
		e.wantLog(s, joined(inputEntry("m1"), finalEntries("new"))...)
		e.wantErr(fmt.Sprintf("round %d: Commit with the old fence", n),
			e.s.Commit(e.ctx, old, round("late")), agent.ErrStaleFence)
	}
}
