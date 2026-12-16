package core

import (
	"errors"
	"fmt"
)

// Sentinel errors a Store, a Waker and the service return. Match them with errors.Is.
var (
	// ErrInvalid marks a value that fails validation. The wrapping error says which field and why.
	ErrInvalid = errors.New("invalid")
	// ErrNotFound means the Job, Task, Schedule or Job spec does not exist.
	ErrNotFound = errors.New("not found")
	// ErrLeased means the Task holds a Lease that has not lapsed, so it cannot be claimed.
	ErrLeased = errors.New("task is leased")
	// ErrNotDue means the Task is not due yet, so it cannot be claimed.
	ErrNotDue = errors.New("task is not due")
	// ErrStaleAttempt means the Attempt is no longer the open Attempt of its Task.
	ErrStaleAttempt = errors.New("stale attempt")
	// ErrConflict means a write lost against a concurrent write, or collides with an existing
	// value. A DuplicateKeyError and a DuplicateNameError match it.
	ErrConflict = errors.New("conflict")
	// ErrCommitUnknown means a write may or may not have been applied; the caller reads back
	// before it retries.
	ErrCommitUnknown = errors.New("commit outcome unknown")
	// ErrNotSucceeded means the Task has not succeeded, so it has no result.
	ErrNotSucceeded = errors.New("task has not succeeded")
	// ErrNoResult means the Task succeeded without a result.
	ErrNoResult = errors.New("task has no result")
	// ErrResultTooLarge means a result or heartbeat payload exceeds its limit.
	ErrResultTooLarge = errors.New("result too large")
)

// DuplicateKeyError reports that a Job with the idempotency Key already exists. JobID is that Job.
// It matches ErrConflict.
type DuplicateKeyError struct {
	Key   string
	JobID string
}

// Error implements error.
func (e *DuplicateKeyError) Error() string {
	return fmt.Sprintf("a job with key %q already exists: %s", e.Key, e.JobID)
}

// Is reports whether target is ErrConflict.
func (e *DuplicateKeyError) Is(target error) bool { return target == ErrConflict }

// DuplicateNameError reports that a Schedule with the Name already exists. ScheduleID is that
// Schedule. It matches ErrConflict.
type DuplicateNameError struct {
	Name       string
	ScheduleID string
}

// Error implements error.
func (e *DuplicateNameError) Error() string {
	return fmt.Sprintf("a schedule named %q already exists: %s", e.Name, e.ScheduleID)
}

// Is reports whether target is ErrConflict.
func (e *DuplicateNameError) Is(target error) bool { return target == ErrConflict }
