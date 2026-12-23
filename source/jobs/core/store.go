package core

import (
	"context"
	"encoding/json"
	"time"

	"go.vipengele.org/commons/execctx"
)

// Store holds the Jobs, their Job specs, Tasks and Attempts, and the Namespaces.
//
// A read is a plain read: it holds nothing open and fences nothing.
//
// A write is one atomic unit: it commits whole or not at all, and no transaction outlives the
// call. Each write may return an error wrapping ErrCommitUnknown, which means the caller does not
// know whether it committed and reads back before it retries; any other error is a known rollback
// that wrote nothing.
//
// A write that records a Wake-up takes it already registered: the service registers the Wake-up
// with the Waker first and passes its handle and sequence number in the input, so the handle
// commits with the state it belongs to. When the write fails with a known rollback, or commits
// without recording the Wake-up, the service cancels it; when the outcome is unknown, it leaves
// it, and an orphan Wake-up finds nothing to do.
//
// A write to a Task is fenced on the state, the attempt and the Wake-up sequence number the caller
// expects, and returns an error wrapping ErrStaleAttempt when the Task no longer has them. Inside
// its atomic write the Store loads the Job and its Job spec, calls the transition of the same name
// on Job (Job.ClaimTask, Job.HeartbeatTask, ...) at the input's Now, and saves Transition.Job; it
// returns the errors the transition returns.
//
// Text an adapter wraps into ErrInvalid never reaches the client: only the message core builds
// for a spec it refuses does.
type Store interface {
	// GetJob returns the Job with the id, or an error wrapping ErrNotFound.
	GetJob(ctx context.Context, id string) (Job, error)
	// GetJobSpec returns the Job spec with the id, or an error wrapping ErrNotFound.
	GetJobSpec(ctx context.Context, id string) (JobSpec, error)
	// ListJobs returns a page of the Jobs that match every set field of the filter, newest
	// first.
	ListJobs(ctx context.Context, filter JobFilter) (JobPage, error)
	// GetTaskResult returns the result of the Task at index of the Job. It returns an error
	// wrapping ErrNotFound when the Job or the Task does not exist, ErrNotSucceeded when the Task
	// has not succeeded and ErrNoResult when it succeeded without a result.
	GetTaskResult(ctx context.Context, job string, index int) (json.RawMessage, error)
	// ListOverdueTasks returns at most limit Tasks that are neither succeeded nor failed and whose
	// WakeAt is earlier than before, oldest WakeAt first.
	ListOverdueTasks(ctx context.Context, before time.Time, limit int) ([]OverdueTask, error)
	// GetNamespace returns the Namespace with the name, or an error wrapping ErrNotFound.
	GetNamespace(ctx context.Context, name string) (Namespace, error)

	// SaveNamespace creates the Namespace or replaces its address.
	SaveNamespace(ctx context.Context, ns Namespace) error
	// CreateJob saves the Job spec and a Job of it whose Tasks are NewTasks(Spec, Due), with the
	// first Task's Wake-up. The Job keeps CorrelationID, which every later read and write returns
	// unchanged. An input CreateJobInput.Validate refuses returns its error, and writes nothing.
	// A Spec whose Key a Job already holds returns a *DuplicateKeyError
	// naming that Job, and writes nothing, even when its Spec ID is also taken; a Spec ID already taken returns an error wrapping
	// ErrConflict, and writes nothing.
	CreateJob(ctx context.Context, in CreateJobInput) (Job, error)
	// ClaimTask claims a Task for the delivery that carries Sequence. It reports each fence as an
	// Outcome rather than an error, and returns an error only for a Job or Task that does not
	// exist (ErrNotFound) and for a failed write. A ClaimRequestID that is the open Attempt's,
	// under a live Lease, returns that Attempt as ClaimGranted with Transition.Repeated set,
	// whatever Sequence it carries.
	ClaimTask(ctx context.Context, in ClaimTaskInput) (ClaimResult, error)
	// HeartbeatTask extends the open Attempt's Lease and replaces its Heartbeat. It leaves the
	// Task's Wake-up as it is: a Wake-up at the earlier Lease expiry finds the Task leased.
	HeartbeatTask(ctx context.Context, in HeartbeatTaskInput) (Transition, error)
	// CompleteTask records the success of the open Attempt with Result and records the next
	// Task's Wake-up on Job.Tasks[Index+1]. The completed Task keeps its Wake-up fields, so the
	// service cancels that Wake-up after the commit.
	CompleteTask(ctx context.Context, in CompleteTaskInput) (Transition, error)
	// RetryTask records the failure of the open Attempt and records the Wake-up at the Task's
	// new Due. With the attempts used up it fails the Task instead, recording no Wake-up; the
	// returned Task is then TaskFailed.
	RetryTask(ctx context.Context, in RetryTaskInput) (Transition, error)
	// FailTask records the permanent failure of the open Attempt, and of its Task and Job. It
	// records no Wake-up.
	FailTask(ctx context.Context, in FailTaskInput) (Transition, error)
	// TimeOutTask settles an Attempt whose Lease lapsed and records the Wake-up at the Task's new
	// Due. With the attempts used up it fails the Task instead, recording no Wake-up; the returned
	// Task is then TaskFailed.
	TimeOutTask(ctx context.Context, in TimeOutTaskInput) (Transition, error)
	// ReplaceTaskWakeup records a new Wake-up on a Task whose WakeSeq is ExpectedSeq, changing
	// nothing else. It returns an error wrapping ErrStaleAttempt when the WakeSeq differs, and
	// ErrNotFound when the Job or the Task does not exist.
	ReplaceTaskWakeup(ctx context.Context, in ReplaceTaskWakeupInput) error
}

// JobFilter selects Jobs for Store.ListJobs. A zero field matches every Job.
type JobFilter struct {
	// Tags are "key:value" pairs; a Job matches when its Job spec carries every one.
	Tags  []string
	State JobState
	// Namespace matches a Job with at least one Task in the Namespace.
	Namespace string
	// Name matches the Job spec's name exactly.
	Name string
	// From and To bound Job.Created to [From, To).
	From time.Time
	To   time.Time
	// Cursor is the NextCursor of the previous page; empty for the first.
	Cursor string
	// Limit caps the page; zero means the Store's default.
	Limit int
}

// JobPage is one page of Store.ListJobs.
type JobPage struct {
	Jobs []Job
	// NextCursor reads the next page; empty on the last.
	NextCursor string
}

// OverdueTask is a Task whose Wake-up is overdue, as Store.ListOverdueTasks returns it.
type OverdueTask struct {
	JobID      string
	Index      int
	WakeSeq    int64
	WakeHandle Handle
	WakeAt     time.Time
	// Namespace and Kind are those of the Task's spec, which a Wake-up delivery carries.
	Namespace string
	Kind      string
}

// CreateJobInput is the input of Store.CreateJob.
type CreateJobInput struct {
	// JobID is the identifier the service assigns, which the first Wake-up already carries.
	JobID string
	// Spec carries its ID and Key, both assigned by the service when the caller gave none.
	Spec JobSpec
	// CorrelationID is Job.CorrelationID, as the caller that queues the Job gave it: empty, or an
	// ID execctx.ValidID accepts.
	CorrelationID string
	// Due is when the first Task may first be claimed.
	Due time.Time
	// WakeSeq, WakeHandle and WakeAt are the first Task's Wake-up.
	WakeSeq    int64
	WakeHandle Handle
	WakeAt     time.Time
	// Now is Job.Created.
	Now time.Time
}

// Validate checks the Job spec and the Correlation ID. It returns an error wrapping ErrInvalid.
func (in CreateJobInput) Validate() error {
	if in.CorrelationID != "" && !execctx.ValidID(in.CorrelationID) {
		return invalidf("correlation id does not match [A-Za-z0-9._-]{1,128}")
	}
	return in.Spec.Validate()
}

// ClaimTaskInput is the input of Store.ClaimTask.
type ClaimTaskInput struct {
	JobID string
	Index int
	// ClaimRequestID is the idempotency token of the claim.
	ClaimRequestID string
	// Sequence is the Wake-up sequence number the delivery carries; the claim is fenced on it.
	Sequence int64
	// Namespace is the claiming Job worker's; a claim for a Task of another Namespace is refused.
	Namespace string
	// WakeSeq, WakeHandle and WakeAt are the Wake-up at the Lease expiry, recorded with a granted
	// claim.
	WakeSeq    int64
	WakeHandle Handle
	WakeAt     time.Time
	Now        time.Time
}

// ClaimOutcome is the answer of a claim.
type ClaimOutcome string

// The outcomes of a claim.
const (
	// ClaimGranted means the claim opened an Attempt, or repeats the claim that did.
	ClaimGranted ClaimOutcome = "granted"
	// ClaimLeased means the Task is executing under a live Lease of another claim.
	ClaimLeased ClaimOutcome = "leased"
	// ClaimNotDue means the Task is pending and due later.
	ClaimNotDue ClaimOutcome = "not_due"
	// ClaimLapsed means the open Attempt's Lease lapsed and the Task waits for TimeOutTask.
	ClaimLapsed ClaimOutcome = "lapsed"
	// ClaimRefused means the claim's Namespace is not the Task's.
	ClaimRefused ClaimOutcome = "refused"
	// ClaimStale means the delivery's sequence number is not the Task's WakeSeq, the Task is
	// waiting, or the ClaimRequestID is that of an Attempt that has ended.
	ClaimStale ClaimOutcome = "stale"
	// ClaimFinished means the Task has succeeded or failed.
	ClaimFinished ClaimOutcome = "finished"
)

// ClaimResult is the result of Store.ClaimTask.
type ClaimResult struct {
	Outcome ClaimOutcome
	// Transition holds the Job as saved for a granted claim, and as read for every other outcome,
	// with TaskIndex set. Transition.Attempt is defined only for a granted claim.
	Transition Transition
	// Spec is the Job's Job spec.
	Spec JobSpec
	// PreviousHeartbeat is the last Heartbeat of the Attempt before the granted one; nil when
	// there is none.
	PreviousHeartbeat *Heartbeat
	// Recorded reports that the claim committed the input's Wake-up. It is true only for a
	// granted claim that is not Repeated; otherwise the service cancels that Wake-up.
	Recorded bool
}

// HeartbeatTaskInput is the input of Store.HeartbeatTask.
type HeartbeatTaskInput struct {
	JobID   string
	Index   int
	Attempt int
	// Sequence is the WakeSeq the service read; the write is fenced on it.
	Sequence int64
	Payload  json.RawMessage
	Now      time.Time
}

// CompleteTaskInput is the input of Store.CompleteTask.
type CompleteTaskInput struct {
	JobID   string
	Index   int
	Attempt int
	// Sequence is the WakeSeq the service read; the write is fenced on it.
	Sequence int64
	Result   json.RawMessage
	// WakeSeq, WakeHandle and WakeAt are the next Task's Wake-up; zero when the Task is the
	// Job's last.
	WakeSeq    int64
	WakeHandle Handle
	WakeAt     time.Time
	Now        time.Time
}

// RetryTaskInput is the input of Store.RetryTask.
type RetryTaskInput struct {
	JobID   string
	Index   int
	Attempt int
	// Sequence is the WakeSeq the service read; the write is fenced on it.
	Sequence int64
	// RetryAfter is the delay the Job worker asks for, capped at MaxBackoff; zero or less means
	// the spec's Backoff. WakeAt is computed from the capped delay.
	RetryAfter time.Duration
	Error      string
	// WakeSeq, WakeHandle and WakeAt are the Wake-up at the Task's new Due.
	WakeSeq    int64
	WakeHandle Handle
	WakeAt     time.Time
	Now        time.Time
}

// FailTaskInput is the input of Store.FailTask.
type FailTaskInput struct {
	JobID   string
	Index   int
	Attempt int
	// Sequence is the WakeSeq the service read; the write is fenced on it.
	Sequence int64
	Error    string
	Now      time.Time
}

// TimeOutTaskInput is the input of Store.TimeOutTask.
type TimeOutTaskInput struct {
	JobID   string
	Index   int
	Attempt int
	// Sequence is the WakeSeq the delivery carries; the write is fenced on it.
	Sequence int64
	// WakeSeq, WakeHandle and WakeAt are the Wake-up at the Task's new Due.
	WakeSeq    int64
	WakeHandle Handle
	WakeAt     time.Time
	Now        time.Time
}

// ReplaceTaskWakeupInput is the input of Store.ReplaceTaskWakeup.
type ReplaceTaskWakeupInput struct {
	JobID       string
	Index       int
	ExpectedSeq int64
	NewSeq      int64
	Handle      Handle
	WakeAt      time.Time
}
