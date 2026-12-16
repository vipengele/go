package core

import (
	"encoding/json"
	"time"
)

// DefaultMaxResultBytes is the largest Task result the service accepts.
const DefaultMaxResultBytes = 256 << 10

// TaskState is the stored state of a Task.
type TaskState string

// The states of a Task.
const (
	// TaskWaiting means an earlier Task has not succeeded yet.
	TaskWaiting TaskState = "waiting"
	// TaskPending means the Task waits for its Due time or for a claim.
	TaskPending TaskState = "pending"
	// TaskExecuting means a Job worker holds the Task under a Lease.
	TaskExecuting TaskState = "executing"
	// TaskSucceeded means the Task finished and holds its result.
	TaskSucceeded TaskState = "succeeded"
	// TaskFailed means the Task has no Attempts left.
	TaskFailed TaskState = "failed"
	// TaskTimedOut is the effective state of an executing Task whose Lease has lapsed. Only
	// Task.Effective returns it; it is never stored.
	TaskTimedOut TaskState = "timed_out"
)

// Task is one step of a Job: the run of a TaskSpec.
type Task struct {
	// Index is the 0-based position of the Task in its Job.
	Index int
	State TaskState
	// Result is at most DefaultMaxResultBytes; empty until the Task succeeds with one.
	Result json.RawMessage
	// Due is when the Task may next be claimed.
	Due time.Time
	// StartedAt is the first claim; zero before it.
	StartedAt time.Time
	// CompletedAt is when the Task succeeded or failed; zero before it.
	CompletedAt time.Time
	// WakeSeq is the sequence number of the current Wake-up; a delivery carrying another is stale.
	WakeSeq int64
	// WakeHandle is the handle the Waker returned for the current Wake-up.
	WakeHandle string
	// WakeAt is when the current Wake-up is due.
	WakeAt time.Time
	// Attempts are the claims in order; the last is open while the Task executes.
	Attempts []Attempt
}

// Effective returns the state of the Task at now. A Lease lapses at its LeaseUntil, so an
// executing Task whose open Attempt has a LeaseUntil at or before now reads as TaskTimedOut; every
// other Task reads as its stored state.
func (t Task) Effective(now time.Time) TaskState {
	if t.State != TaskExecuting || len(t.Attempts) == 0 {
		return t.State
	}
	if a := t.Attempts[len(t.Attempts)-1]; a.Open() && !now.Before(a.LeaseUntil) {
		return TaskTimedOut
	}
	return t.State
}
