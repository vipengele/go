package agent

// Kind says what an [Entry] of a session's log records. A Store acts on the kinds it appends
// itself and on the typed fields of an operation, and never decodes a payload.
type Kind string

// The kinds of entry.
const (
	// KindInput is the Input's message, appended by Admit.
	KindInput Kind = "input"
	// KindRound is the assistant message of a Round with its tool results, and the outgoing
	// messages of the final commit.
	KindRound Kind = "round"
	// KindTurn is the record of a Turn, written with its final commit.
	KindTurn Kind = "turn"
	// KindAcknowledgement is the application's Acknowledgement of a Turn, appended by Acknowledge.
	KindAcknowledgement Kind = "acknowledgement"
	// KindAbandoned marks a Turn that was left unfinished and superseded by another Input.
	KindAbandoned Kind = "abandoned"
)

// Entry is one record of a session's log, an envelope around an encoded payload. The log is
// append-only and an entry is never edited.
type Entry struct {
	// Sequence is the position in the session's log, assigned by the Store: strictly increasing
	// and never reused. It is ignored on an Entry passed to a write.
	Sequence int64
	Kind     Kind
	// Payload is the encoded content. A Store keeps and returns it byte for byte.
	Payload []byte
	// Message is the message id of the acknowledged Turn, and Outcome the [Acknowledgement]'s
	// outcome, so a late Acknowledgement is tied to its Turn and its outcome is read without
	// decoding the payload. The Store sets both on a [KindAcknowledgement] entry alone, and they
	// are ignored on an Entry passed to a write.
	Message string
	Outcome Outcome
}

// TurnID names a Turn: the session and the provider's message id of its Input.
type TurnID struct {
	Session string
	Message string
}

// Fence is the proof that a caller holds the Claim of a Turn. Token changes each time the Claim
// is granted. A fence is stale once its Claim expires or is taken over.
type Fence struct {
	Turn  TurnID
	Token int64
}

// Input is what Admit appends to the log and what starts a Turn.
type Input struct {
	// Message is the provider's message id, by which a repeated delivery is recognised.
	Message string
	// Payload is the encoded Input message, stored as a [KindInput] entry.
	Payload []byte
}

// BusyPolicy says what Admit does when the session is held by another Turn.
type BusyPolicy int

// The busy policies.
const (
	// Reject returns a [BusyError] and records nothing.
	Reject BusyPolicy = iota
)

// Outgoing is a message the final commit hands to the application, with the id that names it.
type Outgoing struct {
	ID      string
	Payload []byte
}

// Round is what Commit appends.
type Round struct {
	// Entries are the entries of the Round, appended in order, and kept or dropped together.
	Entries []Entry
	// Final is nil for a Round that continues the Turn.
	Final *Final
}

// Final is what the last Round of a Turn adds.
type Final struct {
	// Outgoing are the messages for the application, appended as [KindRound] entries after the
	// Round's Entries and returned whole when the Turn is replayed.
	Outgoing []Outgoing
	// Record is the encoded turn record, appended as the [KindTurn] entry after the outgoing
	// messages.
	Record []byte
}

// Outcome is how the delivery of a Turn's outgoing messages ended.
type Outcome string

// The outcomes of a delivery.
const (
	Delivered Outcome = "delivered"
	Partial   Outcome = "partial"
	Failed    Outcome = "failed"
)

// Acknowledgement is the application's report on the delivery of a Turn.
type Acknowledgement struct {
	Outcome Outcome
	// Payload is the encoded detail, such as what reached the user, stored as a
	// [KindAcknowledgement] entry.
	Payload []byte
}
