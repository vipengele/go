// Package memstore is an agent.Store held in memory, for tests and for a single process that needs
// no durability. Every operation runs under one mutex, so it is atomic and isolated, and nothing
// survives the process. It keeps every session, with its whole log, for the life of the process
// and has no way to drop one, so memory grows with the number of sessions: it suits tests and
// short-lived processes.
package memstore

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	agent "go.vipengele.org/ai/agent/core"
)

var _ agent.Store = (*Store)(nil)

// Store is an agent.Store in memory. It copies every payload, outgoing message and entry it takes
// and every one it returns, so a caller never aliases what it holds. An operation checks every
// condition before it writes, so a refused one changes nothing. The zero value is not usable; call
// New.
//
// A Claim lapses at its expiry: from that instant its fence is stale for Commit, Renew and Abort,
// whether or not another Admit has taken the Turn over yet, so no write lands under a Claim the
// session no longer reserves for it. The caller repeats Admit to learn the Turn's state:
// Resumed returns a new fence for a Turn still running, and Replayed or InProgress means nothing
// is left to write under the old one. A delivery lease likewise ends at its expiry.
type Store struct {
	mu       sync.Mutex
	clock    agent.Clock
	sessions map[string]*session
	tokens   int64 // the last fence token granted, in any session
}

// session is the log of one session and the Turns of its message ids.
type session struct {
	entries []agent.Entry // entries[i].Sequence is i+1
	turns   map[string]*turn
	last    *turn // the Turn admitted last, the only one that can hold the session
}

// state is where a Turn is in its life.
type state int

const (
	running state = iota
	awaiting
	acknowledged
	abandoned
)

// turn is the Turn of one message id.
type turn struct {
	message string
	state   state

	// token is the fence token of the Claim of a running Turn; 0 once the Claim is aborted.
	token   int64
	expires time.Time // when the Claim lapses

	deliveryLease   time.Duration // from the Admit that last claimed the Turn
	deliveryExpires time.Time     // when the delivery lease of an awaiting Turn ends
	outgoing        []agent.Outgoing
}

// New returns an empty Store that reads every expiry from clock.
func New(clock agent.Clock) *Store {
	return &Store{clock: clock, sessions: map[string]*session{}}
}

// claimed reports whether t is running under a Claim that has not lapsed at now.
func (t *turn) claimed(now time.Time) bool {
	return t.state == running && t.token != 0 && now.Before(t.expires)
}

// delivering reports whether t is awaiting acknowledgement under a delivery lease that has not
// ended at now.
func (t *turn) delivering(now time.Time) bool {
	return t.state == awaiting && now.Before(t.deliveryExpires)
}

// holds reports whether t holds its session at now.
func (t *turn) holds(now time.Time) bool {
	return t.claimed(now) || t.delivering(now)
}

// Admit implements agent.Store.
//
// An Input whose message id names an abandoned Turn is Replayed with no outgoing messages: the
// Store never starts a second Turn for a message id, and an abandoned Turn is finished and has
// nothing to deliver.
func (s *Store) Admit(_ context.Context, name string, input agent.Input, _ agent.BusyPolicy, lease, deliveryLease time.Duration) (agent.Admitted, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	sess := s.sessions[name]

	if sess != nil {
		if t, ok := sess.turns[input.Message]; ok {
			switch {
			case t.holds(now):
				return agent.Admitted{Admission: agent.InProgress}, nil
			case t.state == running:
				return s.claim(name, t, agent.Resumed, now, lease, deliveryLease), nil
			default:
				return agent.Admitted{Admission: agent.Replayed, Outgoing: cloneOutgoing(t.outgoing)}, nil
			}
		}
		if l := sess.last; l != nil && l.holds(now) {
			return agent.Admitted{}, &agent.BusyError{Session: name, Message: l.message}
		}
	} else {
		sess = &session{turns: map[string]*turn{}}
		s.sessions[name] = sess
	}

	if l := sess.last; l != nil && l.state == running {
		l.state = abandoned
		l.token = 0
		sess.append(agent.KindAbandoned, nil)
	}
	sess.append(agent.KindInput, input.Payload)
	t := &turn{message: input.Message}
	sess.turns[input.Message] = t
	sess.last = t
	return s.claim(name, t, agent.Claimed, now, lease, deliveryLease), nil
}

// claim grants t a Claim under a new fence token.
func (s *Store) claim(name string, t *turn, admission agent.Admission, now time.Time, lease, deliveryLease time.Duration) agent.Admitted {
	s.tokens++
	t.token = s.tokens
	t.expires = now.Add(lease)
	t.deliveryLease = deliveryLease
	return agent.Admitted{
		Admission: admission,
		Fence:     agent.Fence{Turn: agent.TurnID{Session: name, Message: t.message}, Token: t.token},
		Expires:   t.expires,
	}
}

// fenced returns the session and the Turn whose current, unlapsed Claim fence is, or an error
// wrapping agent.ErrStaleFence.
func (s *Store) fenced(fence agent.Fence, now time.Time) (*session, *turn, error) {
	if sess := s.sessions[fence.Turn.Session]; sess != nil {
		if t := sess.turns[fence.Turn.Message]; t != nil && t.token == fence.Token && t.claimed(now) {
			return sess, t, nil
		}
	}
	return nil, nil, fmt.Errorf("%w: turn %q of session %q, token %d",
		agent.ErrStaleFence, fence.Turn.Message, fence.Turn.Session, fence.Token)
}

// Renew implements agent.Store.
func (s *Store) Renew(_ context.Context, fence agent.Fence, lease time.Duration) (agent.Renewed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	_, t, err := s.fenced(fence, now)
	if err != nil {
		return agent.Renewed{}, err
	}
	t.expires = now.Add(lease)
	return agent.Renewed{Expires: t.expires}, nil
}

// Commit implements agent.Store.
func (s *Store) Commit(_ context.Context, fence agent.Fence, round agent.Round) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	sess, t, err := s.fenced(fence, now)
	if err != nil {
		return err
	}
	for _, e := range round.Entries {
		sess.append(e.Kind, e.Payload)
	}
	if round.Final == nil {
		return nil
	}
	// The log's KindRound entries share the payloads of t.outgoing: both are Store-owned, never
	// modified, and cloned again on the way out.
	t.outgoing = cloneOutgoing(round.Final.Outgoing)
	for _, o := range t.outgoing {
		sess.own(agent.KindRound, o.Payload)
	}
	sess.append(agent.KindTurn, round.Final.Record)
	t.state = awaiting
	t.token = 0
	t.deliveryExpires = now.Add(t.deliveryLease)
	return nil
}

// Acknowledge implements agent.Store.
func (s *Store) Acknowledge(_ context.Context, id agent.TurnID, ack agent.Acknowledgement) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id.Session]
	if sess == nil {
		return fmt.Errorf("%w: session %q", agent.ErrUnknown, id.Session)
	}
	t := sess.turns[id.Message]
	switch {
	case t == nil:
		return fmt.Errorf("%w: turn %q of session %q", agent.ErrUnknown, id.Message, id.Session)
	case t.state == acknowledged:
		return nil
	case t.state != awaiting:
		return fmt.Errorf("%w: turn %q of session %q has made no final commit", agent.ErrUnknown, id.Message, id.Session)
	}
	sess.append(agent.KindAcknowledgement, ack.Payload)
	last := &sess.entries[len(sess.entries)-1]
	last.Message, last.Outcome = id.Message, ack.Outcome
	t.state = acknowledged
	return nil
}

// Abort implements agent.Store.
func (s *Store) Abort(_ context.Context, fence agent.Fence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, t, err := s.fenced(fence, s.clock.Now())
	if err != nil {
		return err
	}
	t.token = 0
	return nil
}

// Load implements agent.Store.
func (s *Store) Load(_ context.Context, name string, after int64) ([]agent.Entry, error) {
	s.mu.Lock()
	sess := s.sessions[name]
	if sess == nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: session %q", agent.ErrUnknown, name)
	}
	from := int(min(max(after, 0), int64(len(sess.entries))))
	out := slices.Clone(sess.entries[from:])
	s.mu.Unlock()
	// No payload in the log is modified once appended, so it is copied outside the lock.
	for i := range out {
		out[i].Payload = slices.Clone(out[i].Payload)
	}
	return out, nil
}

// append adds an entry of kind with a copy of payload at the next sequence.
func (sess *session) append(kind agent.Kind, payload []byte) {
	sess.own(kind, slices.Clone(payload))
}

// own adds an entry of kind at the next sequence holding payload itself, which the Store owns and
// no one modifies.
func (sess *session) own(kind agent.Kind, payload []byte) {
	sess.entries = append(sess.entries, agent.Entry{
		Sequence: int64(len(sess.entries)) + 1,
		Kind:     kind,
		Payload:  payload,
	})
}

func cloneOutgoing(out []agent.Outgoing) []agent.Outgoing {
	if out == nil {
		return nil
	}
	c := make([]agent.Outgoing, len(out))
	for i, o := range out {
		c[i] = agent.Outgoing{ID: o.ID, Payload: slices.Clone(o.Payload)}
	}
	return c
}
