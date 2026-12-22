package agent

import (
	"context"
	"time"
)

// Admission says what Admit did.
type Admission int

// The admissions.
const (
	// Claimed means the session was free and the Turn is new.
	Claimed Admission = iota + 1
	// Resumed means the Turn of the same message id had an expired or aborted Claim and is
	// claimed again.
	Resumed
	// Replayed means the Turn of the same message id completed, and Admitted.Outgoing holds its
	// outgoing messages. A Turn that was abandoned is Replayed with no outgoing messages.
	Replayed
	// InProgress means the Turn of the same message id is running or awaiting acknowledgement
	// under a live Claim or delivery lease.
	InProgress
)

// Admitted is the answer of Admit. Fence is set when Admission is Claimed or Resumed, Outgoing
// when it is Replayed.
type Admitted struct {
	Admission Admission
	Fence     Fence
	// Expires is when the Claim lapses unless renewed.
	Expires  time.Time
	Outgoing []Outgoing
}

// Renewed is the answer of Renew.
type Renewed struct {
	// Expires is when the Claim now lapses unless renewed again.
	Expires time.Time
}

// Store keeps the sessions of an Agent: each an append-only log of [Entry] values, and the Claim
// that lets one Turn at a time write to it. The Agent is its only caller.
//
// A Store takes a [Clock] when it is built and reads every expiry from it. It never decodes a
// payload, and it returns each payload exactly as it received it.
//
// Every operation is atomic: it applies whole or not at all. An error wrapping ErrOutcomeUnknown
// means the caller does not know which; any other error is a known rollback that wrote nothing.
//
// A Turn is running from Admit until its final Commit, then awaiting acknowledgement until
// Acknowledge or the end of its delivery lease, then complete. A session is free when it has no
// Turn, or its last Turn is complete, or a Turn is awaiting acknowledgement with an expired
// delivery lease, or a running Turn's Claim expired or was aborted.
type Store interface {
	// Admit decides what happens to an Input, and appends its entry when it starts a Turn, in one
	// step; it never
	// starts a second Turn for a message id the session has. A free session is claimed
	// (Claimed), for lease. An Input whose message id has a running Turn with an expired or
	// aborted Claim resumes it (Resumed) under a new fence, which makes the old fence stale, and
	// appends nothing, since the Input is already in the log. An
	// Input whose message id has a completed Turn is Replayed with the outgoing messages, and
	// one whose Turn is running under a live Claim, or awaiting acknowledgement under a live
	// delivery lease, is InProgress, in both cases whatever the policy and appending nothing. When
	// the session is free but holds an unfinished Turn of another message id, an expired or
	// aborted one, Admit appends the abandoned entry for it, then the Input's entry, and claims,
	// in one step. When another Turn holds the session and the message id is new, Reject returns
	// a [BusyError] and records nothing. deliveryLease is how long the Turn will hold the session
	// awaiting acknowledgement after its final Commit. A session that does not exist is created.
	Admit(ctx context.Context, session string, input Input, policy BusyPolicy, lease, deliveryLease time.Duration) (Admitted, error)
	// Renew extends the Claim to lease from now. A fence that is not the current Claim, because
	// its Claim expired, whether or not it was taken over, or because it was aborted or committed
	// final, returns ErrStaleFence; the caller repeats Admit to learn the Turn's state, see [Admitted].
	Renew(ctx context.Context, fence Fence, lease time.Duration) (Renewed, error)
	// Commit appends the entries of one Round atomically, so a tool use and its results are
	// kept or dropped together, and is refused with ErrStaleFence on a fence that is not the
	// current Claim: from its expiry on, whether or not it was taken over, a fence is stale and
	// the caller repeats Admit to learn the Turn's state: Resumed returns a new fence for a Turn
	// still running, and Replayed or InProgress means nothing is left to write under it, see
	// [Admitted]. A Round with Final moves the
	// Turn to awaiting acknowledgement: it appends the outgoing messages and the turn record,
	// ends the Claim and starts the delivery lease, which holds the session until Acknowledge
	// or the end of that lease.
	Commit(ctx context.Context, fence Fence, round Round) error
	// Acknowledge appends the Acknowledgement of a Turn and ends its delivery, completing it.
	// The [KindAcknowledgement] entry carries the Turn's message id and the Acknowledgement's
	// Outcome in its typed fields, and its payload as given, empty or not. It needs no Claim and
	// is accepted late, after the delivery lease ended and even after another Turn claimed the
	// session. A repeated Acknowledge of an acknowledged Turn returns nil and appends nothing. A
	// session or Turn that does not exist, and a Turn that has not made its final Commit, return
	// ErrUnknown.
	Acknowledge(ctx context.Context, turn TurnID, ack Acknowledgement) error
	// Abort releases the Claim without committing, so the same message id resumes the Turn and
	// another one finds the session free. A stale fence returns ErrStaleFence, and a fence whose
	// Claim has expired is stale whether or not it was taken over; the caller repeats Admit
	// to learn the Turn's state, as for Commit.
	Abort(ctx context.Context, fence Fence) error
	// Load returns the entries of the session whose Sequence is greater than after, oldest
	// first, with their payloads exactly as written; after 0 returns the whole log. A session
	// that does not exist returns ErrUnknown.
	Load(ctx context.Context, session string, after int64) ([]Entry, error)
}
