package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// The routes of the Job service, as http.ServeMux patterns. Each request and response body is
// JSON; an error is a Problem.
const (
	// RouteCreateJob takes a CreateJobRequest and answers 201 with a JobView. An existing key is
	// a 409 Problem with CodeDuplicateKey and the existing Job's JobID.
	RouteCreateJob = "POST /jobs"
	// RouteGetJob answers a JobView.
	RouteGetJob = "GET /jobs/{id}"
	// RouteListJobs answers a JobListResponse. Its query parameters are the fields of a
	// JobFilter: tag (repeated), state, namespace, name, from and to (RFC 3339), cursor and
	// limit.
	RouteListJobs = "GET /jobs"
	// RouteGetTaskResult answers a TaskResultResponse; a Task that has not succeeded is a 409
	// Problem with CodeNotSucceeded, and one that succeeded without a result a 404 with
	// CodeNoResult.
	RouteGetTaskResult = "GET /jobs/{id}/tasks/{index}/result"
	// RouteClaim takes a ClaimRequest, with the claim request id in the ClaimRequestIDHeader
	// header, and answers 200 with a ClaimResponse for every outcome. A Job or Task that does not
	// exist is a 404 Problem, never a 200.
	RouteClaim = "POST /jobs/{id}/tasks/{index}/attempts"
	// RouteListAttempts answers an AttemptListResponse.
	RouteListAttempts = "GET /jobs/{id}/tasks/{index}/attempts"
	// RouteHeartbeat takes a HeartbeatRequest and answers a HeartbeatResponse. A payload over
	// HeartbeatLimit is a 422 Problem with CodeHeartbeatTooLarge.
	RouteHeartbeat = "PUT /jobs/{id}/tasks/{index}/attempts/{n}/heartbeat"
	// RouteReport takes a ReportRequest and answers the AttemptView it ended; a repeated report of
	// the outcome the Attempt holds answers that Attempt again. A result over ResultLimit fails
	// the Task permanently.
	RouteReport = "PUT /jobs/{id}/tasks/{index}/attempts/{n}/outcome"
	// RoutePutNamespace takes a NamespaceRequest and answers a NamespaceView.
	RoutePutNamespace = "PUT /namespaces/{name}"
)

// ClaimRequestIDHeader carries the claim request id of RouteClaim; a repeated claim with the same
// id returns the first claim.
const ClaimRequestIDHeader = "Idempotency-Key"

// ProblemContentType is the media type of a Problem body.
const ProblemContentType = "application/problem+json"

// Duration is a time.Duration that travels as a Go duration string, such as "1m30s".
type Duration time.Duration

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration: %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("duration: %w", err)
	}
	*d = Duration(v)
	return nil
}

// CreateJobRequest is the body of RouteCreateJob.
type CreateJobRequest struct {
	Name string `json:"name,omitempty"`
	// Key is the idempotency key; the service generates one when it is empty.
	Key  string   `json:"key,omitempty"`
	Tags []string `json:"tags,omitempty"`
	// CorrelationID is the Correlation ID of the work queuing the Job; empty when it has none. One
	// execctx.ValidID refuses is a 400 Problem with CodeInvalid.
	CorrelationID string `json:"correlationId,omitempty"`
	// Due is when the first Task may first be claimed; zero means now.
	Due   time.Time     `json:"due,omitzero"`
	Tasks []TaskRequest `json:"tasks"`
}

// TaskRequest is one Task of a CreateJobRequest. A zero Timeout, MaxAttempts or Backoff field
// means the service default.
type TaskRequest struct {
	Name        string          `json:"name,omitempty"`
	Namespace   string          `json:"namespace"`
	Kind        string          `json:"kind"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	Timeout     Duration        `json:"timeout,omitzero"`
	MaxAttempts int             `json:"maxAttempts,omitempty"`
	Backoff     *BackoffRequest `json:"backoff,omitempty"`
}

// BackoffRequest is the Backoff of a TaskRequest.
type BackoffRequest struct {
	Initial Duration `json:"initial,omitzero"`
	Factor  float64  `json:"factor,omitempty"`
	Max     Duration `json:"max,omitzero"`
}

// JobView is a Job as RouteGetJob and RouteListJobs answer it.
type JobView struct {
	ID string `json:"id"`
	// Name is the display name, Job.DisplayName of the spec's name.
	Name       string   `json:"name"`
	Key        string   `json:"key"`
	Tags       []string `json:"tags,omitempty"`
	ScheduleID string   `json:"scheduleId,omitempty"`
	Number     int      `json:"number,omitempty"`
	// CorrelationID is Job.CorrelationID.
	CorrelationID string     `json:"correlationId,omitempty"`
	State         JobState   `json:"state"`
	Created       time.Time  `json:"created"`
	StartedAt     time.Time  `json:"startedAt,omitzero"`
	CompletedAt   time.Time  `json:"completedAt,omitzero"`
	Tasks         []TaskView `json:"tasks"`
}

// TaskView is a Task within a JobView. It carries no result and no heartbeat payload.
type TaskView struct {
	Index     int    `json:"index"`
	Name      string `json:"name,omitempty"`
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	// State is the effective state, TaskTimedOut for a lapsed Lease.
	State       TaskState `json:"state"`
	Due         time.Time `json:"due,omitzero"`
	StartedAt   time.Time `json:"startedAt,omitzero"`
	CompletedAt time.Time `json:"completedAt,omitzero"`
	// Attempts is the number of Attempts so far.
	Attempts int `json:"attempts"`
	// LastError is the error of the last Attempt that did not succeed.
	LastError     string         `json:"lastError,omitempty"`
	LastHeartbeat *HeartbeatTime `json:"lastHeartbeat,omitempty"`
}

// HeartbeatTime is when the last Heartbeat arrived, without its payload.
type HeartbeatTime struct {
	At time.Time `json:"at"`
}

// JobListResponse is the body of RouteListJobs.
type JobListResponse struct {
	Jobs []JobView `json:"jobs"`
	// NextCursor is the cursor of the next page; empty on the last.
	NextCursor string `json:"nextCursor,omitempty"`
}

// TaskResultResponse is the body of RouteGetTaskResult.
type TaskResultResponse struct {
	Result json.RawMessage `json:"result"`
}

// ClaimRequest is the body of RouteClaim.
type ClaimRequest struct {
	// Sequence is the Wake-up sequence number of the delivery being claimed.
	Sequence int64 `json:"sequence"`
	// Namespace is the claiming Job worker's.
	Namespace string `json:"namespace"`
}

// ClaimResponse is the body of RouteClaim.
type ClaimResponse struct {
	Outcome ClaimOutcome `json:"outcome"`
	// NextWakeupRegistered reports that a Wake-up of the Task is registered, so the delivery may
	// be acknowledged with a 2xx; a Job worker answers a delivery 5xx without it.
	NextWakeupRegistered bool `json:"nextWakeupRegistered"`
	// Granted is set when Outcome is ClaimGranted.
	Granted *Granted `json:"granted,omitempty"`
}

// Granted is what a granted claim hands the Job worker. The worker runs the Task under
// execctx.ContinueFrom(ctx, "", CorrelationID), which starts a new Correlation ID when
// CorrelationID is empty.
type Granted struct {
	JobID     string          `json:"jobId"`
	JobName   string          `json:"jobName"`
	Task      int             `json:"task"`
	Namespace string          `json:"namespace"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	// Attempt is the number of the granted Attempt.
	Attempt int `json:"attempt"`
	// CorrelationID is Job.CorrelationID.
	CorrelationID string    `json:"correlationId,omitempty"`
	LeaseUntil    time.Time `json:"leaseUntil"`
	// ResultLimit is the largest result in bytes; a larger one fails the Task permanently.
	ResultLimit int `json:"resultLimit"`
	// HeartbeatLimit is the largest heartbeat payload in bytes.
	HeartbeatLimit int `json:"heartbeatLimit"`
	// Tasks summarises every Task of the Job, without results.
	Tasks []TaskSummary `json:"tasks"`
	// PreviousHeartbeat is the last Heartbeat of the previous Attempt, so a retry can resume.
	PreviousHeartbeat *HeartbeatView `json:"previousHeartbeat,omitempty"`
}

// TaskSummary is a Task of the Job as a Granted carries it.
type TaskSummary struct {
	Index     int       `json:"index"`
	Name      string    `json:"name,omitempty"`
	Namespace string    `json:"namespace"`
	Kind      string    `json:"kind"`
	State     TaskState `json:"state"`
}

// HeartbeatView is a Heartbeat with its payload.
type HeartbeatView struct {
	At      time.Time       `json:"at"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// AttemptView is an Attempt as RouteListAttempts and RouteReport answer it.
type AttemptView struct {
	Number     int            `json:"number"`
	Started    time.Time      `json:"started"`
	LeaseUntil time.Time      `json:"leaseUntil"`
	Ended      time.Time      `json:"ended,omitzero"`
	Outcome    AttemptOutcome `json:"outcome,omitempty"`
	Error      string         `json:"error,omitempty"`
	Heartbeat  *HeartbeatView `json:"heartbeat,omitempty"`
}

// AttemptListResponse is the body of RouteListAttempts.
type AttemptListResponse struct {
	Attempts []AttemptView `json:"attempts"`
}

// HeartbeatRequest is the body of RouteHeartbeat. An empty Payload clears the last one.
type HeartbeatRequest struct {
	Payload json.RawMessage `json:"payload,omitempty"`
}

// HeartbeatResponse is the body RouteHeartbeat answers.
type HeartbeatResponse struct {
	// LeaseUntil is the extended Lease.
	LeaseUntil time.Time `json:"leaseUntil"`
}

// ReportOutcome is the outcome a Job worker reports.
type ReportOutcome string

// The outcomes a Job worker reports.
const (
	ReportSucceeded ReportOutcome = "succeeded"
	ReportRetry     ReportOutcome = "retry"
	ReportFailed    ReportOutcome = "failed"
)

// ReportRequest is the body of RouteReport.
type ReportRequest struct {
	Outcome ReportOutcome `json:"outcome"`
	// Result is the result of a success; at most ResultLimit bytes.
	Result json.RawMessage `json:"result,omitempty"`
	// Error is the failure message of a retry or a failure.
	Error string `json:"error,omitempty"`
	// RetryAfter is the delay a retry asks for, capped at MaxBackoff; zero means the Task's Backoff.
	RetryAfter Duration `json:"retryAfter,omitzero"`
}

// NamespaceRequest is the body of RoutePutNamespace.
type NamespaceRequest struct {
	// Address is the base URL Wake-ups of the Namespace's Tasks are delivered to.
	Address string `json:"address"`
}

// NamespaceView is the body RoutePutNamespace answers.
type NamespaceView struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// WakeupRequest is the body of a Wake-up delivery of a Task. It carries references only; the
// payload comes back from the claim.
type WakeupRequest struct {
	JobID     string `json:"jobId"`
	Task      int    `json:"task"`
	Sequence  int64  `json:"sequence"`
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
}

// The stable codes of a Problem.
const (
	CodeInvalid           = "invalid"
	CodeUnauthenticated   = "unauthenticated"
	CodeNotFound          = "not_found"
	CodeDuplicateKey      = "duplicate_key"
	CodeDuplicateName     = "duplicate_name"
	CodeConflict          = "conflict"
	CodeLeased            = "leased"
	CodeNotDue            = "not_due"
	CodeStaleAttempt      = "stale_attempt"
	CodeNotSucceeded      = "not_succeeded"
	CodeNoResult          = "no_result"
	CodeResultTooLarge    = "result_too_large"
	CodeHeartbeatTooLarge = "heartbeat_too_large"
	CodeCommitUnknown     = "commit_unknown"
	CodeInternal          = "internal"
)

// Problem is an RFC 9457 problem details body, with a stable Code and the identifier a conflict
// names.
type Problem struct {
	Type     string `json:"type,omitempty"`
	Title    string `json:"title,omitempty"`
	Status   int    `json:"status,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Instance string `json:"instance,omitempty"`
	Code     string `json:"code"`
	// JobID is the existing Job of a CodeDuplicateKey conflict.
	JobID string `json:"jobId,omitempty"`
	// ScheduleID is the existing Schedule of a CodeDuplicateName conflict.
	ScheduleID string `json:"scheduleId,omitempty"`
}

// ErrorStatus returns the HTTP status and the Problem code of err. ErrResultTooLarge maps to
// CodeResultTooLarge; RouteHeartbeat answers CodeHeartbeatTooLarge for it, with the same status.
// An error that matches no sentinel is a 500 with CodeInternal.
func ErrorStatus(err error) (status int, code string) {
	var dupKey *DuplicateKeyError
	var dupName *DuplicateNameError
	switch {
	case errors.As(err, &dupKey):
		return http.StatusConflict, CodeDuplicateKey
	case errors.As(err, &dupName):
		return http.StatusConflict, CodeDuplicateName
	case errors.Is(err, ErrInvalid):
		return http.StatusBadRequest, CodeInvalid
	case errors.Is(err, ErrUnauthenticated):
		return http.StatusUnauthorized, CodeUnauthenticated
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, CodeNotFound
	case errors.Is(err, ErrNoResult):
		return http.StatusNotFound, CodeNoResult
	case errors.Is(err, ErrNotSucceeded):
		return http.StatusConflict, CodeNotSucceeded
	case errors.Is(err, ErrLeased):
		return http.StatusConflict, CodeLeased
	case errors.Is(err, ErrNotDue):
		return http.StatusConflict, CodeNotDue
	case errors.Is(err, ErrStaleAttempt):
		return http.StatusConflict, CodeStaleAttempt
	case errors.Is(err, ErrConflict):
		return http.StatusConflict, CodeConflict
	case errors.Is(err, ErrResultTooLarge):
		return http.StatusUnprocessableEntity, CodeResultTooLarge
	case errors.Is(err, ErrCommitUnknown):
		return http.StatusServiceUnavailable, CodeCommitUnknown
	default:
		return http.StatusInternalServerError, CodeInternal
	}
}

// NewProblem returns the Problem for err: its status and code from ErrorStatus, the identifier a
// duplicate names, and a detail built only from text core produces, never from the chain err
// wraps, which a store adapter fills with driver text (hosts, credentials, SQL). The detail is
// empty for every status of 500 and above; for a duplicate it is the typed error's own message;
// for CodeInvalid it is the message core built through invalidf, or the ErrInvalid text when err
// carries none; for every other code it is the text of the sentinel the code names.
func NewProblem(err error) Problem {
	status, code := ErrorStatus(err)
	p := Problem{Type: "about:blank", Title: http.StatusText(status), Status: status, Code: code}
	var dupKey *DuplicateKeyError
	var dupName *DuplicateNameError
	hasDupKey := errors.As(err, &dupKey)
	hasDupName := errors.As(err, &dupName)
	switch {
	case status >= http.StatusInternalServerError: // [lydite:exclude_from_mutation][a status of exactly 500 is CodeInternal, whose sentinelFor is nil, so the default case leaves Detail empty as well]
	case hasDupKey:
		p.Detail = dupKey.Error()
	case hasDupName:
		p.Detail = dupName.Error()
	case code == CodeInvalid:
		var ie *invalidError
		if errors.As(err, &ie) {
			p.Detail = ie.Error()
		} else {
			p.Detail = ErrInvalid.Error()
		}
	default:
		if s := sentinelFor(code); s != nil {
			p.Detail = s.Error()
		}
	}
	if hasDupKey {
		p.JobID = dupKey.JobID
	}
	if hasDupName {
		p.ScheduleID = dupName.ScheduleID
	}
	return p
}

// sentinelFor returns the sentinel error a Problem code names, or nil when it names none.
func sentinelFor(code string) error {
	switch code {
	case CodeNotFound:
		return ErrNotFound
	case CodeNoResult:
		return ErrNoResult
	case CodeNotSucceeded:
		return ErrNotSucceeded
	case CodeLeased:
		return ErrLeased
	case CodeNotDue:
		return ErrNotDue
	case CodeStaleAttempt:
		return ErrStaleAttempt
	case CodeConflict:
		return ErrConflict
	case CodeResultTooLarge, CodeHeartbeatTooLarge:
		return ErrResultTooLarge
	case CodeUnauthenticated:
		return ErrUnauthenticated
	default:
		return nil
	}
}
