package storetest

import (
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
)

// The suite only fails against a Store that breaks the contract, so these tests run its cases
// against flawed, a Store that keeps the contract unless it is given a defect, and check that each
// defect produces exactly the failures listed for it: every assertion and every step a case takes
// is there because some defect is caught through it.

// fatal is what recorder.Fatalf panics with, to stop the case the way t.FailNow does.
type fatal struct{}

// recorder is a tb that keeps every failure it is given.
type recorder struct {
	failures []string
}

func (*recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	panic(fatal{})
}

// record runs the case named name against the Stores newStore returns and returns its failures.
func record(t *testing.T, name string, newStore func(agent.Clock) agent.Store) []string {
	t.Helper()
	i := slices.IndexFunc(cases(), func(c testCase) bool { return c.name == name })
	if i < 0 {
		t.Fatalf("no case named %q", name)
	}
	r := &recorder{}
	func() {
		defer func() {
			if p := recover(); p != nil {
				if _, ok := p.(fatal); !ok {
					panic(p)
				}
			}
		}()
		runCase(r, t.Context(), name, cases()[i].run, newStore)
	}()
	return r.failures
}

func TestRunCallsTheFactoryOncePerCase(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	Run(t, func(_ *testing.T, clock agent.Clock) agent.Store {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return newFlawed(clock, "")
	})
	if want := len(cases()); calls != want {
		t.Errorf("Run called the factory %d times, want once for each of the %d cases", calls, want)
	}
}

func TestFlawlessStorePasses(t *testing.T) {
	for _, c := range cases() {
		if got := record(t, c.name, func(clock agent.Clock) agent.Store { return newFlawed(clock, "") }); len(got) != 0 {
			t.Errorf("%s failed a Store with no defect:\n%s", c.name, strings.Join(got, "\n"))
		}
	}
}

// TestDefectsAreCaught runs each case listed for a Store against it and compares its failures with
// the list: each failure has to contain the matching substring, and there have to be as many.
// An empty list is a case the Store has to pass.
func TestDefectsAreCaught(t *testing.T) {
	tests := []struct {
		store func(agent.Clock) agent.Store
		name  string
		cases map[string][]string
	}{
		// AdmitClaims.
		{flawedWith(hidesFreshInput), "", map[string][]string{
			"AdmitClaims": {`log of "AdmitClaims.session1"`, `log of "AdmitClaims.session2"`},
		}},
		{flawedWith(commitDropsEntries), "", map[string][]string{
			"AdmitClaims":               {`log of "AdmitClaims.session1"`, `log of "AdmitClaims.session2"`},
			"AdmitReplaysCompletedTurn": {`log of "AdmitReplaysCompletedTurn.session1"`},
			"ExpiredClaimResumes":       {`log of "ExpiredClaimResumes.session1"`},
			"RoundCommitsAtomically":    {`log of "RoundCommitsAtomically.session1"`},
			"DeliveryLeaseEnds":         {`log of "DeliveryLeaseEnds.session1"`},
		}},
		{flawedWith(numbersInPairs), "", map[string][]string{
			"AdmitClaims": {"sequence 1 follows 1", "sequence 1 follows 1"},
		}},

		// Admit of a message id that already has a Turn.
		{flawedWith(replayAppendsInput), "", map[string][]string{
			"AdmitReplaysCompletedTurn": {`replayed Admit changed the log of "AdmitReplaysCompletedTurn.session1"`, `replayed Admit changed the log of "AdmitReplaysCompletedTurn.session2"`},
		}},
		{flawedWith(forgetsEarlierTurns), "", map[string][]string{
			"AdmitReplaysCompletedTurn": {"replayed outgoing = []"},
		}},
		{flawedWith(inProgressAppendsInput), "", map[string][]string{
			"AdmitReportsTurnInProgress": {"in-progress Admit changed", "in-progress Admit changed", "in-progress Admit changed"},
			"ConcurrentAdmitSameMessage": {`log of "ConcurrentAdmitSameMessage.session1"`},
		}},
		{flawedWith(committedNotInProgress), "", map[string][]string{
			"AdmitReportsTurnInProgress": {`Admit("AdmitReportsTurnInProgress.session1", "m1")`},
		}},
		{flawedWith(resumedNotInProgress), "", map[string][]string{
			"ExpiredClaimResumes": {`Admit("ExpiredClaimResumes.session1", "m1")`},
		}},
		{flawedWith(resumeAppendsInput), "", map[string][]string{
			"RoundCommitsAtomically": {"refused Commit changed", "refused Commit changed"},
		}},
		{flawedWith(lapsedTurnReplayed), "", map[string][]string{
			"LapsedFenceRefused": {`Admit("LapsedFenceRefused.session1", "m1")`},
		}},
		{flawedWith(resumeUnrecorded), "", map[string][]string{
			"AbortReleasesClaim": {"stale fence"},
		}},

		// The session a Turn holds.
		{flawedWith(busyAppendsInput), "", map[string][]string{
			"BusyRejects": {
				"busy Admit changed", "busy Admit changed", "busy Admit changed",
				`log of "BusyRejects.session1"`,
			},
			"ConcurrentAdmitDifferentMessages": {`log of "ConcurrentAdmitDifferentMessages.session1"`},
		}},
		{flawedWith(claimLapsesEarly), "", map[string][]string{
			"BusyRejects": {`Admit("BusyRejects.session1", "m3")`, "busy Admit changed", "Commit({"},
		}},
		{flawedWith(claimLapsesInclusive), "", map[string][]string{
			"LapsedFenceRefused": append(staleWrites("lapsed"), `Admit("LapsedFenceRefused.session1", "m1")`),
		}},
		{flawedWith(claimLapsesLate), "", map[string][]string{
			"RenewExtendsClaim": {`Admit("RenewExtendsClaim.session1", "m2")`},
		}},
		{flawedWith(resumedNotHolding), "", map[string][]string{
			"ExpiredClaimResumes": {`Admit("ExpiredClaimResumes.session1", "m2")`, "busy Admit changed", "Commit({"},
		}},
		{flawedWith(commitReleasesHold), "", map[string][]string{
			"LateAcknowledge": {`Admit("LateAcknowledge.session2", "m3")`, "busy Admit changed", `log of "LateAcknowledge.session2"`},
		}},
		{flawedWith(busyBeforeReplay), "", map[string][]string{
			"AbandonedTurnReplaysEmpty": {`Admit("AbandonedTurnReplaysEmpty.session1", "m1")`},
		}},
		{flawedWith(abandonsBeforeLookup), "", map[string][]string{
			"AbandonedTurnReplaysEmpty": {"Admit of the abandoned id changed"},
		}},
		{flawedWith(noAbandonedEntry), "", map[string][]string{
			"AbortReleasesClaim": {`log of "AbortReleasesClaim.session2"`},
		}},
		{flawedWith(acknowledgedHolds), "", map[string][]string{
			"Load": {},
		}},
		{flawedWith(claimsEveryAdmit), "", map[string][]string{
			"ConcurrentAdmitDifferentMessages": append(slices.Repeat([]string{"also claimed the session"}, concurrency-1),
				`log of "ConcurrentAdmitDifferentMessages.session1"`),
		}},
		{flawedWith(admitRotatesHolder), "", map[string][]string{
			"ConcurrentAdmitSameMessage":       {"stale fence"},
			"ConcurrentAdmitDifferentMessages": {"stale fence"},
		}},
		{firstMessageWins, "m0 wins every race", map[string][]string{
			"ConcurrentAdmitDifferentMessages": {},
		}},

		// Renew.
		{flawedWith(renewIgnored), "", map[string][]string{
			"RenewExtendsClaim": {`Admit("RenewExtendsClaim.session1", "m2")`, "busy Admit changed", `Admit("RenewExtendsClaim.session1", "m1")`},
		}},
		{flawedWith(renewRotatesToken), "", map[string][]string{
			"RenewExtendsClaim": {"stale fence"},
		}},

		// Fences.
		{flawedWith(anyFenceAccepted), "", map[string][]string{
			"ExpiredClaimResumes":    {"Commit with the expired fence", `log of "ExpiredClaimResumes.session1"`},
			"ExpiredTurnAbandoned":   {"Commit with the abandoned Turn's fence", "log after commit"},
			"RoundCommitsAtomically": {"stale Commit", "refused Commit changed"},
			"StaleFenceRefused": slices.Concat(
				stale("taken over"), stale("abandoned"), stale("aborted"), stale("committed final"), stale("acknowledged"),
				stale("wrong token")),
		}},
		{flawedWith(fenceIgnoresExpiry), "", map[string][]string{
			"StaleFenceRefused":      {},
			"RoundCommitsAtomically": {},
		}},
		{flawedWith(tokenAtLeast), "", map[string][]string{
			"StaleFenceRefused": append(staleWrites("wrong token"), "Commit({"),
		}},
		{flawedWith(tokenOnlyLookup), "", map[string][]string{
			"StaleFenceRefused": append(staleWrites("unknown turn"), "Commit({"),
		}},
		{flawedWith(abortKeepsClaim), "", map[string][]string{
			"StaleFenceRefused": staleWrites("aborted"),
		}},
		{flawedWith(awaitingAcceptsAnyFence), "", map[string][]string{
			"StaleFenceRefused":   stale("committed final"),
			"CommitRacesTakeover": slices.Repeat([]string{"Commit with the old fence"}, 32),
		}},
		{flawedWith(acknowledgedAcceptsFence), "", map[string][]string{
			"StaleFenceRefused": staleWrites("acknowledged"),
		}},
		{flawedWith(unknownAbortReleases), "", map[string][]string{
			"StaleFenceRefused": {"stale fence"},
		}},
		{flawedWith(refusedCommitWrites), "", map[string][]string{
			"CommitRacesTakeover": slices.Repeat([]string{`log of "CommitRacesTakeover.session`}, 64),
		}},

		// Commit.
		{flawedWith(tornCommit), "", map[string][]string{
			"RoundCommitsAtomically": {`round("tool use")]`},
		}},
		{flawedWith(tornOnceReadersLoad), "", map[string][]string{
			"RoundCommitsAtomically": {`round("tool use")]`},
		}},
		{flawedWith(loadFailsMidCommit), "", map[string][]string{
			"RoundCommitsAtomically": {"Load during Commit read load failed"},
		}},
		{flawedWith(keepsCallerSequence), "", map[string][]string{
			"RoundCommitsAtomically": slices.Concat(
				slices.Repeat([]string{"sequence 99 follows 99"}, 6),
				slices.Repeat([]string{"kept the Sequence the caller passed"}, 4),
				slices.Repeat([]string{"sequence 99 follows 99"}, 6)),
		}},
		{flawedWith(keepsCallerOutcome), "", map[string][]string{
			"RoundCommitsAtomically": {`round("tool use", "m1", "failed")`},
		}},
		{flawedWith(finalDropsOutgoing), "", map[string][]string{
			"FinalCommitAwaitsAcknowledgement": {"log of", "log of", "log of"},
		}},

		// The delivery lease.
		{flawedWith(deliveryLeaseEarly), "", map[string][]string{
			"AdmitReportsTurnInProgress":       {`Admit("AdmitReportsTurnInProgress.session1", "m1")`},
			"FinalCommitAwaitsAcknowledgement": {"want a *BusyError", "busy Admit changed", "log of", "want admission"},
			"DeliveryLeaseEnds":                {"want a *BusyError", "busy Admit changed", "want admission"},
		}},
		{flawedWith(finalReleases), "", map[string][]string{
			"FinalCommitAwaitsAcknowledgement": {
				"want a *BusyError", "busy Admit changed",
				"want a *BusyError",
				"log of", "want admission",
			},
		}},
		{flawedWith(deliveryFromAdmit), "", map[string][]string{
			"DeliveryLeaseEnds": {"want a *BusyError", "busy Admit changed", "want admission"},
		}},

		// Acknowledge.
		{flawedWith(lateAckRefused), "", map[string][]string{
			"LateAcknowledge": {"Session:LateAcknowledge.session1 "},
		}},
		{flawedWith(lateAckUnlogged), "", map[string][]string{
			"LateAcknowledge": {`log of "LateAcknowledge.session1"`, `log of "LateAcknowledge.session2"`},
		}},
		{flawedWith(repeatAckAppends), "", map[string][]string{
			"LateAcknowledge": {"repeated Acknowledge changed"},
		}},
		{flawedWith(ackAcceptsCommitted), "", map[string][]string{
			"AcknowledgeUnknown": {"Acknowledge of a running Turn", "refused Acknowledge changed", "stale fence"},
		}},
		{flawedWith(ackCreatesSession), "", map[string][]string{
			"AcknowledgeUnknown": {"Load of the session Acknowledge named"},
		}},
		{flawedWith(ackRefused), "", map[string][]string{
			"AcknowledgeUnknown": {"Acknowledge("},
		}},
		{flawedWith(ackDropsMessage), "", map[string][]string{
			"AdmitReplaysCompletedTurn":        {`log of "AdmitReplaysCompletedTurn.session1"`},
			"FinalCommitAwaitsAcknowledgement": {"log of", "log of"},
			"LateAcknowledge":                  {`log of "LateAcknowledge.session1"`, `acknowledgement("", "", "failed")`},
			"Load":                             {"log = "},
			"PayloadBytes":                     {"log of", "log of", "log of"},
		}},
		{flawedWith(ackDropsOutcome), "", map[string][]string{
			"AdmitReplaysCompletedTurn":        {`log of "AdmitReplaysCompletedTurn.session1"`},
			"FinalCommitAwaitsAcknowledgement": {"log of", "log of"},
			"LateAcknowledge":                  {`log of "LateAcknowledge.session1"`, `acknowledgement("", "m1", "")`},
			"Load":                             {"log = "},
			"PayloadBytes":                     {"log of", "log of", "log of"},
		}},

		// Load and payloads.
		{flawedWith(sequenceFromZero), "", map[string][]string{
			"Load": append([]string{"first sequence = 0"}, slices.Repeat([]string{"Load after"}, 10)...),
		}},
		{flawedWith(aliasesInput), "", map[string][]string{
			"PayloadBytes": {"log of", "log of", "replayed outgoing ="},
		}},
		{flawedWith(aliasesLoad), "", map[string][]string{
			"PayloadBytes": {"log of", "log of"},
		}},
		{flawedWith(aliasesReplay), "", map[string][]string{
			"PayloadBytes": {"after mutating an earlier replay"},
		}},
	}
	for _, tt := range tests {
		name := tt.name
		if name == "" {
			name = string(tt.store(nil).(*flawed).defect)
		}
		t.Run(name, func(t *testing.T) {
			for c, want := range tt.cases {
				got := record(t, c, tt.store)
				ok := len(got) == len(want)
				for i := 0; ok && i < len(want); i++ {
					ok = strings.Contains(got[i], want[i])
				}
				if !ok {
					t.Errorf("%s: failures\n%s\nwant %d failures containing\n%s",
						c, strings.Join(got, "\n"), len(want), strings.Join(want, "\n"))
				}
			}
		})
	}
}

// stale is what fenceStaleOn reports when a Store accepts the stale fence everywhere.
func stale(what string) []string {
	return []string{what + ": Commit", what + ": final Commit", what + ": Renew", what + ": Abort", what + " changed"}
}

// staleWrites is what fenceStaleOn reports when a Store accepts the stale fence for a Commit,
// whose final Round leaves no Claim for Renew and Abort to accept.
func staleWrites(what string) []string {
	return []string{what + ": Commit", what + ": final Commit", what + " changed"}
}

// defect names the one way a flawed Store breaks the contract; "" is none.
type defect string

const (
	hidesFreshInput          defect = "Load leaves out an Input nothing follows"
	commitDropsEntries       defect = "Commit drops the Round's entries"
	numbersInPairs           defect = "two entries in a row share a sequence"
	replayAppendsInput       defect = "a replaying Admit appends the Input"
	forgetsEarlierTurns      defect = "only the last Turn of a session replays its outgoing messages"
	inProgressAppendsInput   defect = "an in-progress Admit appends the Input"
	committedNotInProgress   defect = "a running Turn that has committed is replayed"
	resumedNotInProgress     defect = "Admit resumes a resumed Turn again"
	resumeAppendsInput       defect = "a resuming Admit appends the Input"
	lapsedTurnReplayed       defect = "a lapsed Turn is replayed, not resumed"
	resumeUnrecorded         defect = "a resumed Claim's token is not recorded"
	busyAppendsInput         defect = "a busy Admit appends the Input"
	claimLapsesEarly         defect = "a Claim lapses before its expiry"
	claimLapsesInclusive     defect = "a Claim is still live at its expiry"
	claimLapsesLate          defect = "a Claim lapses well after its expiry"
	resumedNotHolding        defect = "a resumed Claim does not hold the session"
	commitReleasesHold       defect = "a Turn that has committed does not hold the session"
	busyBeforeReplay         defect = "the busy check runs before the message id is looked up"
	abandonsBeforeLookup     defect = "Admit abandons a free session's Turn before looking the message id up"
	noAbandonedEntry         defect = "abandoning a Turn appends nothing"
	acknowledgedHolds        defect = "an acknowledged Turn holds the session until its Claim's expiry"
	claimsEveryAdmit         defect = "every Admit of a new message id claims the session"
	admitRotatesHolder       defect = "an Admit that finds the session held changes the holder's token"
	renewIgnored             defect = "Renew reports an expiry it does not keep"
	renewRotatesToken        defect = "Renew changes the token"
	anyFenceAccepted         defect = "any fence of an existing Turn is accepted"
	fenceIgnoresExpiry       defect = "a fence is accepted after its Claim lapses"
	tokenAtLeast             defect = "a fence with a higher token is accepted"
	tokenOnlyLookup          defect = "a fence is matched by its token, whatever Turn it names"
	abortKeepsClaim          defect = "Abort keeps the Claim"
	awaitingAcceptsAnyFence  defect = "any fence of a Turn awaiting acknowledgement is accepted"
	acknowledgedAcceptsFence defect = "the fence of an acknowledged Turn is accepted"
	unknownAbortReleases     defect = "Abort of an unknown Turn releases the session's Claim"
	refusedCommitWrites      defect = "a refused Commit writes its entries"
	tornCommit               defect = "Commit writes a Round's entries one at a time"
	tornOnceReadersLoad      defect = "Commit writes a Round's entries one at a time once every reader has loaded"
	loadFailsMidCommit       defect = "Load fails while a Commit is half written"
	keepsCallerSequence      defect = "Commit keeps the Sequence the caller passes"
	keepsCallerOutcome       defect = "Commit keeps the Message and Outcome the caller passes"
	finalDropsOutgoing       defect = "a final Commit logs no outgoing message"
	deliveryLeaseEarly       defect = "a delivery lease ends before its expiry"
	finalReleases            defect = "a final Commit releases the session at once"
	deliveryFromAdmit        defect = "a delivery lease runs from Admit"
	lateAckRefused           defect = "Acknowledge after the delivery lease is refused"
	lateAckUnlogged          defect = "Acknowledge after the delivery lease appends nothing"
	repeatAckAppends         defect = "a repeated Acknowledge appends again"
	ackAcceptsCommitted      defect = "Acknowledge accepts a running Turn that has committed"
	ackCreatesSession        defect = "Acknowledge in an unknown session creates it"
	ackRefused               defect = "Acknowledge refuses every Turn"
	ackDropsMessage          defect = "Acknowledge logs no message id"
	ackDropsOutcome          defect = "Acknowledge logs no outcome"
	sequenceFromZero         defect = "sequences start at 0"
	aliasesInput             defect = "the Store keeps the caller's payloads"
	aliasesLoad              defect = "Load returns the Store's payloads"
	aliasesReplay            defect = "Admit replays the Store's outgoing messages"
)

// readerDelay is how long a Load of tornOnceReadersLoad waits before it is counted.
const readerDelay = 10 * time.Millisecond

func flawedWith(d defect) func(agent.Clock) agent.Store {
	return func(clock agent.Clock) agent.Store { return newFlawed(clock, d) }
}

// firstMessageWins returns a Store in which an Admit of a message id other than m0 waits until m0
// has been admitted. It keeps the contract; a race of Admits is always won by m0.
func firstMessageWins(clock agent.Clock) agent.Store {
	return &m0First{Store: newFlawed(clock, ""), admitted: make(chan struct{})}
}

type m0First struct {
	agent.Store
	admitted chan struct{}
}

func (s *m0First) Admit(ctx context.Context, session string, in agent.Input, policy agent.BusyPolicy, lease, deliveryLease time.Duration) (agent.Admitted, error) {
	if in.Message == "m0" {
		defer close(s.admitted)
	} else {
		<-s.admitted
	}
	return s.Store.Admit(ctx, session, in, policy, lease, deliveryLease)
}

// flawed is an agent.Store in memory, built like memstore, with one defect switched on.
type flawed struct {
	defect defect
	clock  agent.Clock

	mu       sync.Mutex
	sessions map[string]*fsession
	tokens   int64
	partial  chan struct{} // closed by the Load that reads a half-written Round
	loads    atomic.Int64  // Loads started
}

type fsession struct {
	entries []agent.Entry
	turns   map[string]*fturn
	last    *fturn
}

type fstate int

const (
	running fstate = iota
	awaiting
	acknowledged
	abandoned
)

type fturn struct {
	message   string
	state     fstate
	token     int64 // 0 once aborted or abandoned
	claimedAt time.Time
	expires   time.Time
	resumed   bool
	committed bool

	deliveryLease   time.Duration
	deliveryExpires time.Time
	outgoing        []agent.Outgoing
}

func newFlawed(clock agent.Clock, d defect) *flawed {
	return &flawed{defect: d, clock: clock, sessions: map[string]*fsession{}}
}

func (f *flawed) claimed(t *fturn, now time.Time) bool {
	expires := t.expires
	switch f.defect {
	case claimLapsesEarly:
		expires = expires.Add(-2 * past)
	case claimLapsesLate:
		expires = expires.Add(10 * past)
	}
	live := now.Before(expires)
	if f.defect == claimLapsesInclusive {
		live = !now.After(expires)
	}
	return t.state == running && t.token != 0 && live
}

func (f *flawed) holds(t *fturn, now time.Time) bool {
	return f.claimed(t, now) ||
		t.state == awaiting && now.Before(t.deliveryExpires) ||
		f.defect == acknowledgedHolds && t.state == acknowledged && now.Before(t.expires)
}

func (f *flawed) append(sess *fsession, kind agent.Kind, payload []byte) {
	seq := int64(len(sess.entries)) + 1
	switch f.defect {
	case sequenceFromZero:
		seq--
	case numbersInPairs:
		seq = int64(len(sess.entries))/2 + 1
	}
	if f.defect != aliasesInput {
		payload = slices.Clone(payload)
	}
	sess.entries = append(sess.entries, agent.Entry{Sequence: seq, Kind: kind, Payload: payload})
}

func (f *flawed) abandon(sess *fsession, t *fturn) {
	t.state = abandoned
	t.token = 0
	if f.defect != noAbandonedEntry {
		f.append(sess, agent.KindAbandoned, nil)
	}
}

func (f *flawed) claim(name string, t *fturn, admission agent.Admission, now time.Time, lease, deliveryLease time.Duration) agent.Admitted {
	f.tokens++
	if f.defect != resumeUnrecorded || admission != agent.Resumed {
		t.token = f.tokens
	}
	t.claimedAt = now
	t.expires = now.Add(lease)
	t.resumed = admission == agent.Resumed
	t.deliveryLease = deliveryLease
	return agent.Admitted{
		Admission: admission,
		Fence:     agent.Fence{Turn: agent.TurnID{Session: name, Message: t.message}, Token: f.tokens},
		Expires:   t.expires,
	}
}

func (f *flawed) rotate(t *fturn) {
	f.tokens++
	t.token = f.tokens
}

func (f *flawed) Admit(_ context.Context, name string, in agent.Input, _ agent.BusyPolicy, lease, deliveryLease time.Duration) (agent.Admitted, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.clock.Now()
	sess := f.sessions[name]
	if sess == nil {
		sess = &fsession{turns: map[string]*fturn{}}
		f.sessions[name] = sess
	}
	l := sess.last
	held := l != nil && f.holds(l, now) &&
		(f.defect != resumedNotHolding || !l.resumed) &&
		(f.defect != commitReleasesHold || !l.committed)
	busy := &agent.BusyError{Session: name}
	if l != nil {
		busy.Message = l.message
	}

	if f.defect == busyBeforeReplay && held && l.message != in.Message {
		return agent.Admitted{}, busy
	}
	if f.defect == abandonsBeforeLookup && l != nil && !held && l.state == running {
		f.abandon(sess, l)
	}
	if t := sess.turns[in.Message]; t != nil {
		switch {
		case f.defect == committedNotInProgress && t.state == running && t.committed:
			return agent.Admitted{Admission: agent.Replayed}, nil
		case f.defect == resumedNotInProgress && t.resumed && f.claimed(t, now):
			return f.claim(name, t, agent.Resumed, now, lease, deliveryLease), nil
		case f.holds(t, now):
			if f.defect == inProgressAppendsInput {
				f.append(sess, agent.KindInput, in.Payload)
			}
			if f.defect == admitRotatesHolder {
				f.rotate(t)
			}
			return agent.Admitted{Admission: agent.InProgress}, nil
		case t.state == running && f.defect != lapsedTurnReplayed:
			if f.defect == resumeAppendsInput {
				f.append(sess, agent.KindInput, in.Payload)
			}
			return f.claim(name, t, agent.Resumed, now, lease, deliveryLease), nil
		default:
			if f.defect == replayAppendsInput {
				f.append(sess, agent.KindInput, in.Payload)
			}
			out := t.outgoing
			if f.defect == forgetsEarlierTurns && t != sess.last {
				out = nil
			}
			if f.defect != aliasesReplay {
				out = cloneOutgoing(out)
			}
			return agent.Admitted{Admission: agent.Replayed, Outgoing: out}, nil
		}
	}
	if held && f.defect != claimsEveryAdmit {
		if f.defect == busyAppendsInput {
			f.append(sess, agent.KindInput, in.Payload)
		}
		if f.defect == admitRotatesHolder {
			f.rotate(l)
		}
		return agent.Admitted{}, busy
	}
	if l != nil && l.state == running && f.defect != claimsEveryAdmit {
		f.abandon(sess, l)
	}
	f.append(sess, agent.KindInput, in.Payload)
	t := &fturn{message: in.Message}
	sess.turns[in.Message] = t
	sess.last = t
	return f.claim(name, t, agent.Claimed, now, lease, deliveryLease), nil
}

// fenced returns the session and the Turn fence holds a current Claim of, or ErrStaleFence.
func (f *flawed) fenced(fence agent.Fence, now time.Time) (*fsession, *fturn, error) {
	stale := fmt.Errorf("%w: %+v", agent.ErrStaleFence, fence)
	sess := f.sessions[fence.Turn.Session]
	if sess == nil {
		return nil, nil, stale
	}
	t := sess.turns[fence.Turn.Message]
	if f.defect == tokenOnlyLookup {
		for _, x := range sess.turns {
			if x.token == fence.Token {
				t = x
			}
		}
	}
	if t == nil {
		return nil, nil, stale
	}
	ok := t.token == fence.Token && f.claimed(t, now)
	switch f.defect {
	case anyFenceAccepted:
		ok = true
	case fenceIgnoresExpiry:
		ok = t.token == fence.Token && t.token != 0 && t.state == running
	case tokenAtLeast:
		ok = fence.Token >= t.token && f.claimed(t, now)
	case awaitingAcceptsAnyFence:
		ok = ok || t.state == awaiting
	case acknowledgedAcceptsFence:
		ok = ok || t.state == acknowledged && t.token == fence.Token
	}
	if !ok {
		return nil, nil, stale
	}
	return sess, t, nil
}

func (f *flawed) Renew(_ context.Context, fence agent.Fence, lease time.Duration) (agent.Renewed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.clock.Now()
	_, t, err := f.fenced(fence, now)
	if err != nil {
		return agent.Renewed{}, err
	}
	expires := now.Add(lease)
	if f.defect != renewIgnored {
		t.expires = expires
	}
	if f.defect == renewRotatesToken {
		f.rotate(t)
	}
	return agent.Renewed{Expires: expires}, nil
}

func (f *flawed) Commit(_ context.Context, fence agent.Fence, round agent.Round) error {
	// tornOnceReadersLoad tears only a Commit called after RoundCommitsAtomically's readers have
	// made concurrency Loads between them, which only the case's wait for them makes certain:
	// each Load is counted readerDelay after it starts, so a Commit that does not wait finds the
	// count short. The count is read before the lock, which readers keep taking while Commit
	// waits for it.
	tear := f.defect == tornCommit || f.defect == loadFailsMidCommit ||
		f.defect == tornOnceReadersLoad && f.loads.Load() >= concurrency
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.clock.Now()
	sess, t, err := f.fenced(fence, now)
	if err != nil {
		if s := f.sessions[fence.Turn.Session]; s != nil && f.defect == refusedCommitWrites {
			for _, e := range round.Entries {
				f.append(s, e.Kind, e.Payload)
			}
		}
		return err
	}
	for i, e := range round.Entries {
		if f.defect == commitDropsEntries {
			break
		}
		if tear && i == 1 {
			partial := make(chan struct{})
			f.partial = partial
			f.mu.Unlock()
			<-partial
			f.mu.Lock()
		}
		f.append(sess, e.Kind, e.Payload)
		if f.defect == keepsCallerSequence {
			sess.entries[len(sess.entries)-1].Sequence = e.Sequence
		}
		if f.defect == keepsCallerOutcome {
			sess.entries[len(sess.entries)-1].Message = e.Message
			sess.entries[len(sess.entries)-1].Outcome = e.Outcome
		}
	}
	if round.Final == nil {
		t.committed = true
		return nil
	}
	if f.defect != finalDropsOutgoing {
		for _, o := range round.Final.Outgoing {
			f.append(sess, agent.KindRound, o.Payload)
		}
	}
	f.append(sess, agent.KindTurn, round.Final.Record)
	t.state = awaiting
	switch f.defect {
	case deliveryLeaseEarly:
		t.deliveryExpires = now.Add(t.deliveryLease - 2*past)
	case finalReleases:
		t.deliveryExpires = now
	case deliveryFromAdmit:
		t.deliveryExpires = t.claimedAt.Add(t.deliveryLease)
	default:
		t.deliveryExpires = now.Add(t.deliveryLease)
	}
	t.outgoing = round.Final.Outgoing
	if f.defect != aliasesInput {
		t.outgoing = cloneOutgoing(t.outgoing)
	}
	return nil
}

func (f *flawed) Acknowledge(_ context.Context, id agent.TurnID, ack agent.Acknowledgement) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	unknown := fmt.Errorf("%w: %+v", agent.ErrUnknown, id)
	sess := f.sessions[id.Session]
	if sess == nil {
		if f.defect == ackCreatesSession {
			f.sessions[id.Session] = &fsession{turns: map[string]*fturn{}}
		}
		return unknown
	}
	t := sess.turns[id.Message]
	switch {
	case f.defect == ackRefused || t == nil:
		return unknown
	case t.state == acknowledged:
		if f.defect == repeatAckAppends {
			f.append(sess, agent.KindAcknowledgement, ack.Payload)
		}
		return nil
	case f.defect == ackAcceptsCommitted && t.state == running && t.committed:
	case t.state != awaiting:
		return unknown
	}
	late := t.state == awaiting && !f.clock.Now().Before(t.deliveryExpires)
	if late && f.defect == lateAckRefused {
		return unknown
	}
	if !late || f.defect != lateAckUnlogged {
		f.append(sess, agent.KindAcknowledgement, ack.Payload)
		last := &sess.entries[len(sess.entries)-1]
		if f.defect != ackDropsMessage {
			last.Message = id.Message
		}
		if f.defect != ackDropsOutcome {
			last.Outcome = ack.Outcome
		}
	}
	t.state = acknowledged
	return nil
}

func (f *flawed) Abort(_ context.Context, fence agent.Fence) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, t, err := f.fenced(fence, f.clock.Now())
	if err != nil {
		if s := f.sessions[fence.Turn.Session]; f.defect == unknownAbortReleases && s != nil && s.turns[fence.Turn.Message] == nil {
			s.last.token = 0
		}
		return err
	}
	if f.defect != abortKeepsClaim {
		t.token = 0
	}
	return nil
}

func (f *flawed) Load(_ context.Context, name string, after int64) ([]agent.Entry, error) {
	if f.defect == tornOnceReadersLoad {
		time.Sleep(readerDelay)
	}
	f.loads.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	sess := f.sessions[name]
	if sess == nil {
		return nil, fmt.Errorf("%w: session %q", agent.ErrUnknown, name)
	}
	out := []agent.Entry{}
	for _, e := range sess.entries {
		if e.Sequence <= after && (f.defect != sequenceFromZero || e.Sequence < after) {
			continue
		}
		if f.defect != aliasesLoad {
			e.Payload = slices.Clone(e.Payload)
		}
		out = append(out, e)
	}
	if f.partial != nil {
		close(f.partial)
		f.partial = nil
		if f.defect == loadFailsMidCommit {
			return nil, errors.New("load failed")
		}
	}
	if n := len(out); f.defect == hidesFreshInput && n > 0 && out[n-1].Kind == agent.KindInput {
		out = out[:n-1]
	}
	return out, nil
}

func cloneOutgoing(out []agent.Outgoing) []agent.Outgoing {
	c := make([]agent.Outgoing, len(out))
	for i, o := range out {
		c[i] = agent.Outgoing{ID: o.ID, Payload: slices.Clone(o.Payload)}
	}
	return c
}
