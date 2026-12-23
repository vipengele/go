package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func roundTrip[T any](t *testing.T, in T) {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal %T: %v", in, err)
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal %T from %s: %v", in, b, err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("%T round trip through %s:\n got %+v\nwant %+v", in, b, out, in)
	}
}

func TestContractRoundTrips(t *testing.T) {
	at := time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)
	hb := &HeartbeatView{At: at, Payload: json.RawMessage(`{"step":2}`)}

	roundTrip(t, CreateJobRequest{
		Name: "nightly", Key: "k1", Tags: []string{"env:prod"}, CorrelationID: "c1", Due: at,
		Tasks: []TaskRequest{{
			Name: "send", Namespace: "billing", Kind: "invoice.send", Payload: json.RawMessage(`{"id":1}`),
			Timeout: Duration(90 * time.Second), MaxAttempts: 4,
			Backoff: &BackoffRequest{Initial: Duration(time.Second), Factor: 2, Max: Duration(time.Minute)},
		}},
	})
	roundTrip(t, JobListResponse{NextCursor: "c2", Jobs: []JobView{{
		ID: "j1", Name: "nightly #3", Key: "k1", Tags: []string{"env:prod"}, ScheduleID: "s1", Number: 3,
		CorrelationID: "c1", State: JobRunning, Created: at, StartedAt: at,
		Tasks: []TaskView{{
			Index: 0, Name: "send", Namespace: "billing", Kind: "invoice.send", State: TaskTimedOut,
			Due: at, StartedAt: at, Attempts: 2, LastError: "boom", LastHeartbeat: &HeartbeatTime{At: at},
		}},
	}}})
	roundTrip(t, TaskResultResponse{Result: json.RawMessage(`{"ok":true}`)})
	roundTrip(t, ClaimRequest{Sequence: 7, Namespace: "billing"})
	roundTrip(t, ClaimResponse{Outcome: ClaimLeased, NextWakeupRegistered: true})
	roundTrip(t, ClaimResponse{Outcome: ClaimGranted, Granted: &Granted{
		JobID: "j1", JobName: "nightly", Task: 1, Namespace: "billing", Kind: "invoice.send",
		Payload: json.RawMessage(`{"id":1}`), Attempt: 2, CorrelationID: "c1", LeaseUntil: at,
		ResultLimit: DefaultMaxResultBytes, HeartbeatLimit: DefaultMaxHeartbeatBytes,
		Tasks:             []TaskSummary{{Index: 0, Namespace: "billing", Kind: "a", State: TaskSucceeded}},
		PreviousHeartbeat: hb,
	}})
	roundTrip(t, AttemptListResponse{Attempts: []AttemptView{
		{Number: 1, Started: at, LeaseUntil: at, Ended: at, Outcome: OutcomeRetried, Error: "boom", Heartbeat: hb},
		{Number: 2, Started: at, LeaseUntil: at},
	}})
	roundTrip(t, HeartbeatRequest{Payload: json.RawMessage(`{"step":3}`)})
	roundTrip(t, HeartbeatResponse{LeaseUntil: at})
	roundTrip(t, ReportRequest{Outcome: ReportRetry, Error: "boom", RetryAfter: Duration(30 * time.Second)})
	roundTrip(t, ReportRequest{Outcome: ReportSucceeded, Result: json.RawMessage(`[1,2]`)})
	roundTrip(t, NamespaceRequest{Address: "https://billing.example/jobs"})
	roundTrip(t, NamespaceView{Name: "billing", Address: "https://billing.example/jobs"})
	roundTrip(t, WakeupRequest{JobID: "j1", Task: 1, Sequence: 7, Namespace: "billing", Kind: "invoice.send"})
	roundTrip(t, Problem{
		Type: "about:blank", Title: "Conflict", Status: 409, Detail: "d", Instance: "/jobs",
		Code: CodeDuplicateKey, JobID: "j1", ScheduleID: "s1",
	})
}

func TestContractWireNames(t *testing.T) {
	b, err := json.Marshal(ReportRequest{Outcome: ReportRetry, RetryAfter: Duration(90 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"outcome":"retry","retryAfter":"1m30s"}`; string(b) != want {
		t.Errorf("ReportRequest = %s, want %s", b, want)
	}
	b, err = json.Marshal(TaskView{Namespace: "n", Kind: "k", State: TaskPending})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"index":0,"namespace":"n","kind":"k","state":"pending","attempts":0}`; string(b) != want {
		t.Errorf("zero times are not omitted: TaskView = %s, want %s", b, want)
	}
}

func TestDurationRejectsInvalid(t *testing.T) {
	for _, in := range []string{`90`, `"ninety"`} {
		var d Duration
		if err := json.Unmarshal([]byte(in), &d); err == nil {
			t.Errorf("Duration accepted %s as %v", in, time.Duration(d))
		}
	}
}

func TestErrorStatus(t *testing.T) {
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{fmt.Errorf("wrapped: %w", &DuplicateKeyError{Key: "k", JobID: "j"}), http.StatusConflict, CodeDuplicateKey},
		{&DuplicateNameError{Name: "n", ScheduleID: "s"}, http.StatusConflict, CodeDuplicateName},
		{invalidf("bad"), http.StatusBadRequest, CodeInvalid},
		{ErrUnauthenticated, http.StatusUnauthorized, CodeUnauthenticated},
		{fmt.Errorf("%w: job j", ErrNotFound), http.StatusNotFound, CodeNotFound},
		{ErrNoResult, http.StatusNotFound, CodeNoResult},
		{ErrNotSucceeded, http.StatusConflict, CodeNotSucceeded},
		{ErrLeased, http.StatusConflict, CodeLeased},
		{ErrNotDue, http.StatusConflict, CodeNotDue},
		{ErrStaleAttempt, http.StatusConflict, CodeStaleAttempt},
		{ErrConflict, http.StatusConflict, CodeConflict},
		{ErrResultTooLarge, http.StatusUnprocessableEntity, CodeResultTooLarge},
		{ErrCommitUnknown, http.StatusServiceUnavailable, CodeCommitUnknown},
		{errors.New("disk on fire"), http.StatusInternalServerError, CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			status, code := ErrorStatus(tt.err)
			if status != tt.status || code != tt.code {
				t.Errorf("ErrorStatus(%v) = %d, %q; want %d, %q", tt.err, status, code, tt.status, tt.code)
			}
		})
	}
}

func TestNewProblem(t *testing.T) {
	p := NewProblem(fmt.Errorf("create: %w", &DuplicateKeyError{Key: "k", JobID: "j1"}))
	if p.Status != http.StatusConflict || p.Code != CodeDuplicateKey || p.JobID != "j1" || p.Title != "Conflict" {
		t.Errorf("duplicate key Problem = %+v", p)
	}
	if !strings.Contains(p.Detail, `"k"`) {
		t.Errorf("duplicate key detail = %q, want the key", p.Detail)
	}
	if p := NewProblem(&DuplicateNameError{Name: "n", ScheduleID: "s1"}); p.ScheduleID != "s1" || p.Code != CodeDuplicateName {
		t.Errorf("duplicate name Problem = %+v", p)
	}
	if p := NewProblem(fmt.Errorf("%w: dsn=postgres://secret", ErrCommitUnknown)); p.Status != http.StatusServiceUnavailable || p.Detail != "" {
		t.Errorf("commit-unknown problem = %+v, want status 503 and no detail", p)
	}
	if p := NewProblem(fmt.Errorf("%w: dsn=postgres://secret", ErrConflict)); p.Status != http.StatusConflict || strings.Contains(p.Detail, "secret") || p.Detail == "" {
		t.Errorf("conflict problem = %+v, want the sentinel text without the wrapped chain", p)
	}
	if p := NewProblem(fmt.Errorf("%w: dsn=postgres://secret", ErrNotFound)); p.Detail != ErrNotFound.Error() {
		t.Errorf("not-found detail = %q, want %q", p.Detail, ErrNotFound.Error())
	}
	if p := NewProblem(fmt.Errorf("dsn=postgres://secret: %w", &DuplicateKeyError{Key: "k", JobID: "j1"})); strings.Contains(p.Detail, "secret") || !strings.Contains(p.Detail, `"k"`) || p.JobID != "j1" {
		t.Errorf("wrapped duplicate key Problem = %+v, want the key and no wrapped text", p)
	}
	if p := NewProblem(fmt.Errorf("%w: dsn=postgres://secret", ErrStaleAttempt)); strings.Contains(p.Detail, "secret") || p.Detail == "" {
		t.Errorf("stale-attempt problem = %+v, want the sentinel text alone", p)
	}
	if p := NewProblem(errors.New("dsn=postgres://secret")); p.Status != http.StatusInternalServerError || p.Detail != "" {
		t.Errorf("internal Problem = %+v, want no detail", p)
	}
	if p := NewProblem(fmt.Errorf("%w: dsn=postgres://secret", ErrInvalid)); p.Status != http.StatusBadRequest || p.Code != CodeInvalid || p.Detail != ErrInvalid.Error() || strings.Contains(p.Detail, "secret") {
		t.Errorf("invalid sentinel problem = %+v, want the sentinel text without the wrapped chain", p)
	}
	if p := NewProblem(fmt.Errorf("create: %w", JobSpec{}.Validate())); p.Code != CodeInvalid || !strings.Contains(p.Detail, "at least one task") || strings.Contains(p.Detail, "create") {
		t.Errorf("invalid spec problem = %+v, want the validation text without the wrapping", p)
	}
	if p := NewProblem(fmt.Errorf("store dsn=postgres://secret: %w", invalidf("bad"))); p.Detail != ErrInvalid.Error()+": bad" || strings.Contains(p.Detail, "secret") {
		t.Errorf("wrapped invalid problem = %+v, want %q", p, ErrInvalid.Error()+": bad")
	}
}
