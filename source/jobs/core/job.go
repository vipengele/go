package core

import (
	"fmt"
	"time"
)

// JobState is the state of a Job.
type JobState string

// The states of a Job.
const (
	JobPending   JobState = "pending"
	JobRunning   JobState = "running"
	JobSucceeded JobState = "succeeded"
	JobFailed    JobState = "failed"
)

// Job is the run of a JobSpec.
type Job struct {
	ID     string
	SpecID string
	// ScheduleID is the Schedule that created the Job; empty for a one-off Job.
	ScheduleID string
	// Number is the occurrence ordinal within the Schedule; 0 for a one-off Job.
	Number int
	// CorrelationID is the Correlation ID of whatever queued the Job; empty when it had none.
	CorrelationID string
	Created       time.Time
	State         JobState
	// StartedAt is the first claim of any Task; zero before it.
	StartedAt time.Time
	// CompletedAt is when the Job succeeded or failed; zero before it.
	CompletedAt time.Time
	Tasks       []Task
}

// DisplayName is "<spec name> #<Number>" for a Job a Schedule created and the spec name for a
// one-off Job. It is derived, never stored, and not unique.
func (j Job) DisplayName(specName string) string {
	if j.Number > 0 {
		return fmt.Sprintf("%s #%d", specName, j.Number)
	}
	return specName
}
