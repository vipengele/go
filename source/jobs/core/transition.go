package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"
	"unicode/utf8"
)

// Service defaults for the zero fields of a TaskSpec.
const (
	// DefaultTimeout is the Lease length of a Task whose spec has no Timeout.
	DefaultTimeout = 5 * time.Minute
	// DefaultMaxAttempts is the attempt limit of a Task whose spec has no MaxAttempts.
	DefaultMaxAttempts = 3
	// DefaultBackoffInitial is the delay before the second Attempt when Backoff.Initial is zero.
	DefaultBackoffInitial = time.Second
	// DefaultBackoffFactor multiplies the delay after each Attempt when Backoff.Factor is zero.
	DefaultBackoffFactor = 2.0
	// DefaultBackoffMax caps the delay when Backoff.Max is zero.
	DefaultBackoffMax = 5 * time.Minute
)

// DefaultBackoff returns the Backoff a zero Backoff stands for.
func DefaultBackoff() Backoff {
	return Backoff{Initial: DefaultBackoffInitial, Factor: DefaultBackoffFactor, Max: DefaultBackoffMax}
}

// Delay returns the delay after the Attempt numbered attempt (1-based) fails:
// min(Max, Initial*Factor^(attempt-1)), with each zero field read as its default. An attempt below
// 1 reads as 1.
func (b Backoff) Delay(attempt int) time.Duration {
	d := DefaultBackoff()
	if b.Initial > 0 {
		d.Initial = b.Initial
	}
	if b.Factor > 0 {
		d.Factor = b.Factor
	}
	if b.Max > 0 {
		d.Max = b.Max
	}
	delay := float64(d.Initial) * math.Pow(d.Factor, float64(max(attempt, 1)-1))
	// The comparison is in float64, so a product past the range of time.Duration caps at Max
	// instead of overflowing.
	if delay >= float64(d.Max) {
		return d.Max
	}
	return time.Duration(delay)
}

func (t TaskSpec) timeout() time.Duration {
	if t.Timeout > 0 {
		return t.Timeout
	}
	return DefaultTimeout
}

func (t TaskSpec) maxAttempts() int {
	if t.MaxAttempts > 0 {
		return t.MaxAttempts
	}
	return DefaultMaxAttempts
}

// NewTasks returns the initial Tasks of a run of spec: the first pending and due at due, every
// later one waiting.
func NewTasks(spec JobSpec, due time.Time) []Task {
	tasks := make([]Task, len(spec.Tasks))
	for i := range tasks {
		tasks[i] = Task{Index: i, State: TaskWaiting}
	}
	if len(tasks) > 0 {
		tasks[0].State = TaskPending
		tasks[0].Due = due
	}
	return tasks
}

// Transition is the result of a state transition of a Job: the whole new aggregate, and the Task
// it acted on. Job is the value a Store saves, in one atomic write fenced on what it read; Task,
// Attempt and Next read from it.
//
// The transitions never touch WakeSeq, WakeHandle or WakeAt. The service registers the next
// Wake-up and sets those fields on Job.Tasks before the Store saves Job, so the handle and the
// sequence number commit with the state they belong to.
type Transition struct {
	Job Job
	// TaskIndex is the index of the Task the transition acted on.
	TaskIndex int
	// Repeated reports a claim that repeats the open Attempt's ClaimRequestID; Job is unchanged
	// and there is nothing to save.
	Repeated bool
}

// Task returns the Task the transition acted on.
func (r Transition) Task() Task { return r.Job.Tasks[r.TaskIndex] }

// Attempt returns the Attempt the transition opened, extended or closed.
func (r Transition) Attempt() Attempt {
	a := r.Job.Tasks[r.TaskIndex].Attempts
	return a[len(a)-1]
}

// Next returns the Task a success made pending, and false when the transition made none.
func (r Transition) Next() (Task, bool) {
	if r.Task().State != TaskSucceeded || r.TaskIndex+1 >= len(r.Job.Tasks) {
		return Task{}, false
	}
	return r.Job.Tasks[r.TaskIndex+1], true
}

// The transitions below are the state machine of a Task and its Job, and its only
// implementation. Each one is pure: it reads the time from now, makes no I/O, leaves the receiver
// untouched and returns the changed aggregate in a Transition. A Store loads the Job, calls the
// transition and saves Transition.Job atomically. index names the Task; spec, where a transition
// takes one, is the TaskSpec at index of the Job's JobSpec, since a Job holds only its SpecID. An
// index outside the Job returns an error wrapping ErrNotFound.
//
// Every write to an Attempt is fenced on the attempt number the caller holds. It returns
// ErrStaleAttempt unless the Task is executing and its open Attempt has that number and a Lease
// that has not lapsed at now. A Lease lapses at its LeaseUntil: from that instant it reads as
// TaskTimedOut, and only TimeOutTask acts on it.

// ClaimTask grants a claim of a pending Task that is due at now. It opens Attempt number
// len(Attempts)+1 with a Lease until now plus the spec's Timeout, sets Task.StartedAt on the
// Task's first claim and moves the Job to running, with Job.StartedAt on its first claim.
//
// A claim whose non-empty claimRequestID is the open Attempt's, under a live Lease, returns that
// Attempt with Repeated set. Otherwise it refuses with an error wrapping
//   - ErrLeased for an executing Task under a live Lease,
//   - ErrNotDue for a pending Task due after now,
//   - ErrStaleAttempt when claimRequestID is that of an Attempt that has ended,
//   - ErrConflict for a Task that is waiting, succeeded or failed, and for an executing Task whose
//     Lease lapsed, which TimeOutTask settles before the Task can be claimed again.
func (j Job) ClaimTask(index int, spec TaskSpec, claimRequestID string, now time.Time) (Transition, error) {
	if err := j.checkIndex(index); err != nil {
		return Transition{}, err
	}
	t := j.Tasks[index]
	switch t.State {
	case TaskExecuting:
		if len(t.Attempts) == 0 {
			return Transition{}, fmt.Errorf("%w: task %d is executing with no attempt", ErrConflict, index)
		}
		a := t.Attempts[len(t.Attempts)-1]
		if t.Effective(now) == TaskTimedOut {
			return Transition{}, fmt.Errorf("%w: task %d: lease lapsed at %s", ErrConflict, index, a.LeaseUntil)
		}
		if claimRequestID != "" && a.ClaimRequestID == claimRequestID {
			return Transition{Job: j.clone(), TaskIndex: index, Repeated: true}, nil
		}
		return Transition{}, fmt.Errorf("%w: task %d until %s", ErrLeased, index, a.LeaseUntil)
	case TaskPending:
		if t.Due.After(now) {
			return Transition{}, fmt.Errorf("%w: task %d is due at %s", ErrNotDue, index, t.Due)
		}
	default:
		return Transition{}, fmt.Errorf("%w: task %d is %s", ErrConflict, index, t.State)
	}
	if claimRequestID != "" {
		for _, a := range t.Attempts {
			if a.ClaimRequestID == claimRequestID {
				return Transition{}, fmt.Errorf("%w: claim %q is attempt %d, which has ended", ErrStaleAttempt, claimRequestID, a.Number)
			}
		}
	}

	n := j.clone()
	nt := &n.Tasks[index]
	nt.Attempts = append(nt.Attempts, Attempt{
		Number:         len(nt.Attempts) + 1,
		ClaimRequestID: claimRequestID,
		Started:        now,
		LeaseUntil:     now.Add(spec.timeout()),
	})
	nt.State = TaskExecuting
	if nt.StartedAt.IsZero() {
		nt.StartedAt = now
	}
	n.State = JobRunning
	if n.StartedAt.IsZero() {
		n.StartedAt = now
	}
	return Transition{Job: n, TaskIndex: index}, nil
}

// HeartbeatTask extends the open Attempt's Lease to now plus the spec's Timeout and replaces its
// Heartbeat with payload at now; an empty payload clears it. A payload over
// DefaultMaxHeartbeatBytes returns an error wrapping ErrResultTooLarge and changes nothing.
func (j Job) HeartbeatTask(index int, spec TaskSpec, attempt int, payload json.RawMessage, now time.Time) (Transition, error) {
	if err := j.checkOpen(index, attempt, now); err != nil {
		return Transition{}, err
	}
	if len(payload) > DefaultMaxHeartbeatBytes {
		return Transition{}, fmt.Errorf("%w: heartbeat payload of %d bytes exceeds %d", ErrResultTooLarge, len(payload), DefaultMaxHeartbeatBytes)
	}
	n := j.clone()
	a := n.openAttempt(index)
	a.LeaseUntil = now.Add(spec.timeout())
	a.Heartbeat = nil
	if len(payload) > 0 {
		a.Heartbeat = &Heartbeat{At: now, Payload: bytes.Clone(payload)}
	}
	return Transition{Job: n, TaskIndex: index}, nil
}

// CompleteTask records the success of the open Attempt with result: the Attempt ends succeeded,
// the Task succeeds with result, and the next Task becomes pending and due at now, or the Job
// succeeds after its last Task. Of two success reports, the first is kept and the second is
// stale.
//
// A result over DefaultMaxResultBytes returns an error wrapping ErrResultTooLarge and changes
// nothing. It is a permanent failure, not a retry: the caller then calls FailTask with it.
func (j Job) CompleteTask(index, attempt int, result json.RawMessage, now time.Time) (Transition, error) {
	if err := j.checkOpen(index, attempt, now); err != nil {
		return Transition{}, err
	}
	if len(result) > DefaultMaxResultBytes {
		return Transition{}, fmt.Errorf("%w: result of %d bytes exceeds %d", ErrResultTooLarge, len(result), DefaultMaxResultBytes)
	}
	n := j.clone()
	n.end(index, OutcomeSucceeded, "", now)
	nt := &n.Tasks[index]
	nt.State = TaskSucceeded
	nt.Result = bytes.Clone(result)
	nt.CompletedAt = now
	if index+1 < len(n.Tasks) {
		next := &n.Tasks[index+1]
		next.State = TaskPending
		next.Due = now
	} else {
		n.State = JobSucceeded
		n.CompletedAt = now
	}
	return Transition{Job: n, TaskIndex: index}, nil
}

// RetryTask records the failure of the open Attempt with errMsg, stored truncated to
// MaxErrorBytes. While the Attempt's number is
// below the spec's MaxAttempts, the Attempt ends retried and the Task becomes pending, due at now
// plus retryAfter when it is positive and plus the spec's Backoff delay otherwise. A retryAfter
// above MaxBackoff is capped at MaxBackoff, so the Task never falls due later than a Waker's
// MaxAhead covers; a caller computing the retry's Wake-up time uses the capped delay. With the
// attempts used up it is FailTask.
func (j Job) RetryTask(index int, spec TaskSpec, attempt int, retryAfter time.Duration, errMsg string, now time.Time) (Transition, error) {
	if err := j.checkOpen(index, attempt, now); err != nil {
		return Transition{}, err
	}
	if attempt >= spec.maxAttempts() {
		return j.FailTask(index, attempt, errMsg, now)
	}
	delay := min(retryAfter, MaxBackoff)
	if delay <= 0 {
		delay = spec.Backoff.Delay(attempt)
	}
	n := j.clone()
	n.end(index, OutcomeRetried, errMsg, now)
	n.retry(index, now.Add(delay))
	return Transition{Job: n, TaskIndex: index}, nil
}

// FailTask records the permanent failure of the open Attempt with errMsg, stored truncated to
// MaxErrorBytes: the Attempt ends
// failed, and the Task and the Job fail at now.
func (j Job) FailTask(index, attempt int, errMsg string, now time.Time) (Transition, error) {
	if err := j.checkOpen(index, attempt, now); err != nil {
		return Transition{}, err
	}
	n := j.clone()
	n.end(index, OutcomeFailed, errMsg, now)
	n.fail(index, now)
	return Transition{Job: n, TaskIndex: index}, nil
}

// TimeOutTask settles an executing Task whose open Attempt, numbered attempt, has a Lease that
// has lapsed at now, its LeaseUntil being at or before now. The Attempt ends timed out and counts
// against the spec's MaxAttempts: while attempts remain the Task becomes pending, due at now plus
// the spec's Backoff delay, and with them used up the Task and the Job fail.
//
// It returns an error wrapping ErrStaleAttempt unless the Task is executing with an open Attempt
// of that number, and ErrLeased while that Attempt's Lease is live.
func (j Job) TimeOutTask(index int, spec TaskSpec, attempt int, now time.Time) (Transition, error) {
	if err := j.checkAttempt(index, attempt); err != nil {
		return Transition{}, err
	}
	if t := j.Tasks[index]; t.Effective(now) != TaskTimedOut {
		return Transition{}, fmt.Errorf("%w: task %d until %s", ErrLeased, index, t.Attempts[len(t.Attempts)-1].LeaseUntil)
	}
	n := j.clone()
	n.end(index, OutcomeTimedOut, "", now)
	if attempt >= spec.maxAttempts() {
		n.fail(index, now)
	} else {
		n.retry(index, now.Add(spec.Backoff.Delay(attempt)))
	}
	return Transition{Job: n, TaskIndex: index}, nil
}

func (j Job) checkIndex(index int) error {
	if index < 0 || index >= len(j.Tasks) {
		return fmt.Errorf("%w: task %d of a job with %d", ErrNotFound, index, len(j.Tasks))
	}
	return nil
}

// checkAttempt fences a write on the Task executing with an open Attempt numbered attempt.
func (j Job) checkAttempt(index, attempt int) error {
	if err := j.checkIndex(index); err != nil {
		return err
	}
	t := j.Tasks[index]
	if t.State != TaskExecuting || len(t.Attempts) == 0 {
		return fmt.Errorf("%w: task %d is %s", ErrStaleAttempt, index, t.State)
	}
	if a := t.Attempts[len(t.Attempts)-1]; !a.Open() || a.Number != attempt {
		return fmt.Errorf("%w: attempt %d is not the open attempt of task %d", ErrStaleAttempt, attempt, index)
	}
	return nil
}

// checkOpen is checkAttempt, and refuses an Attempt whose Lease has lapsed at now.
func (j Job) checkOpen(index, attempt int, now time.Time) error {
	if err := j.checkAttempt(index, attempt); err != nil {
		return err
	}
	if j.Tasks[index].Effective(now) == TaskTimedOut {
		return fmt.Errorf("%w: the lease of attempt %d of task %d lapsed", ErrStaleAttempt, attempt, index)
	}
	return nil
}

// openAttempt returns the last Attempt of the Task at index, in place.
func (j *Job) openAttempt(index int) *Attempt {
	a := j.Tasks[index].Attempts
	return &a[len(a)-1]
}

// end closes the open Attempt of the Task at index. It writes in place, so it is called only on a
// clone.
func (j *Job) end(index int, outcome AttemptOutcome, errMsg string, now time.Time) {
	a := j.openAttempt(index)
	a.Ended = now
	a.Outcome = outcome
	a.Error = truncateError(errMsg)
}

// truncateError cuts msg to at most MaxErrorBytes, backing up to the start of a rune so the
// result does not end in a partial one.
func truncateError(msg string) string {
	if len(msg) <= MaxErrorBytes {
		return msg
	}
	cut := MaxErrorBytes
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut]
}

// retry makes the Task at index pending again at due. It writes in place, on a clone only.
func (j *Job) retry(index int, due time.Time) {
	t := &j.Tasks[index]
	t.State = TaskPending
	t.Due = due
}

// fail fails the Task at index and its Job. It writes in place, on a clone only.
func (j *Job) fail(index int, now time.Time) {
	t := &j.Tasks[index]
	t.State = TaskFailed
	t.CompletedAt = now
	j.State = JobFailed
	j.CompletedAt = now
}

// clone returns a deep copy of j, so a transition writes to it without touching j or anything
// j's caller holds.
func (j Job) clone() Job {
	j.Tasks = slices.Clone(j.Tasks)
	for i := range j.Tasks {
		t := &j.Tasks[i]
		t.Result = bytes.Clone(t.Result)
		t.Attempts = slices.Clone(t.Attempts)
		for k := range t.Attempts {
			if hb := t.Attempts[k].Heartbeat; hb != nil {
				t.Attempts[k].Heartbeat = &Heartbeat{At: hb.At, Payload: bytes.Clone(hb.Payload)}
			}
		}
	}
	return j
}
