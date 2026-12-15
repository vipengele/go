package core

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func t0() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

// testSpec is a Task spec with a one-minute Lease, two attempts and a 10s, x3, 1m backoff.
func testSpec() TaskSpec {
	return TaskSpec{
		Namespace:   "billing",
		Kind:        "invoice.send",
		Timeout:     time.Minute,
		MaxAttempts: 2,
		Backoff:     Backoff{Initial: 10 * time.Second, Factor: 3, Max: time.Minute},
	}
}

// newJob returns a pending Job of n Tasks, the first due at t0.
func newJob(n int) Job {
	spec := JobSpec{Tasks: make([]TaskSpec, n)}
	return Job{ID: "j1", SpecID: "s1", Created: t0(), State: JobPending, Tasks: NewTasks(spec, t0())}
}

// mustTr returns a transition that has to succeed.
func mustTr(t *testing.T) func(Transition, error) Transition {
	return func(tr Transition, err error) Transition {
		t.Helper()
		if err != nil {
			t.Fatalf("transition: %v", err)
		}
		return tr
	}
}

// must returns the Job of a transition that has to succeed.
func must(t *testing.T) func(Transition, error) Job {
	return func(tr Transition, err error) Job {
		t.Helper()
		return mustTr(t)(tr, err).Job
	}
}

// claimed returns newJob(n) with Task 0 claimed at t0 as attempt 1 by request "r1".
func claimed(t *testing.T, n int) Job {
	t.Helper()
	return must(t)(newJob(n).ClaimTask(0, testSpec(), "r1", t0()))
}

// lapsed is a time after the Lease of claimed's Attempt.
func lapsed() time.Time { return t0().Add(time.Minute + time.Second) }

func TestNewTasks(t *testing.T) {
	got := NewTasks(JobSpec{Tasks: make([]TaskSpec, 3)}, t0())
	want := []Task{
		{Index: 0, State: TaskPending, Due: t0()},
		{Index: 1, State: TaskWaiting},
		{Index: 2, State: TaskWaiting},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NewTasks = %+v, want %+v", got, want)
	}
	if got := NewTasks(JobSpec{}, t0()); len(got) != 0 {
		t.Errorf("NewTasks of a spec with no Tasks = %+v, want none", got)
	}
}

func TestClaimTaskGrants(t *testing.T) {
	now := t0().Add(5 * time.Second)
	tr, err := newJob(2).ClaimTask(0, testSpec(), "r1", now)
	if err != nil {
		t.Fatal(err)
	}
	want := Attempt{Number: 1, ClaimRequestID: "r1", Started: now, LeaseUntil: now.Add(time.Minute)}
	if got := tr.Attempt(); !reflect.DeepEqual(got, want) {
		t.Errorf("Attempt = %+v, want %+v", got, want)
	}
	if task := tr.Task(); task.State != TaskExecuting || !task.StartedAt.Equal(now) {
		t.Errorf("Task = %+v", task)
	}
	if tr.Job.State != JobRunning || !tr.Job.StartedAt.Equal(now) || tr.Repeated {
		t.Errorf("Job = %+v, Repeated = %v", tr.Job, tr.Repeated)
	}
	if tr.Job.Tasks[1].State != TaskWaiting {
		t.Errorf("next Task = %q, want waiting", tr.Job.Tasks[1].State)
	}

	// A second claim, after a retry, keeps the Task's and the Job's first StartedAt.
	j := must(t)(tr.Job.RetryTask(0, testSpec(), 1, time.Second, "boom", now))
	later := now.Add(time.Hour)
	tr = mustTr(t)(j.ClaimTask(0, testSpec(), "r2", later))
	if a := tr.Attempt(); a.Number != 2 || !a.LeaseUntil.Equal(later.Add(time.Minute)) {
		t.Errorf("second Attempt = %+v", a)
	}
	if !tr.Task().StartedAt.Equal(now) || !tr.Job.StartedAt.Equal(now) {
		t.Errorf("StartedAt moved: task %s, job %s", tr.Task().StartedAt, tr.Job.StartedAt)
	}
}

func TestClaimTaskDefaultTimeout(t *testing.T) {
	tr := mustTr(t)(newJob(1).ClaimTask(0, TaskSpec{}, "", t0()))
	if got := tr.Attempt().LeaseUntil; !got.Equal(t0().Add(DefaultTimeout)) {
		t.Errorf("LeaseUntil = %s, want t0+%s", got, DefaultTimeout)
	}
}

func TestClaimTaskRefusals(t *testing.T) {
	succeeded := must(t)(claimed(t, 1).CompleteTask(0, 1, nil, t0()))
	failed := must(t)(claimed(t, 1).FailTask(0, 1, "boom", t0()))
	retried := must(t)(claimed(t, 1).RetryTask(0, testSpec(), 1, time.Second, "boom", t0()))
	tests := []struct {
		name  string
		job   Job
		index int
		reqID string
		now   time.Time
		want  error
	}{
		{"not due", newJob(1), 0, "r1", t0().Add(-time.Nanosecond), ErrNotDue},
		{"live lease", claimed(t, 1), 0, "r2", t0().Add(time.Minute - time.Nanosecond), ErrLeased},
		{"lease at its LeaseUntil", claimed(t, 1), 0, "r2", t0().Add(time.Minute), ErrConflict},
		{"live lease, no request id", claimed(t, 1), 0, "", t0(), ErrLeased},
		{"lapsed lease", claimed(t, 1), 0, "r2", lapsed(), ErrConflict},
		{"lapsed lease, same request id", claimed(t, 1), 0, "r1", lapsed(), ErrConflict},
		{"waiting", newJob(2), 1, "r1", t0(), ErrConflict},
		{"succeeded", succeeded, 0, "r2", t0(), ErrConflict},
		{"failed", failed, 0, "r2", t0(), ErrConflict},
		{"request id of an ended attempt", retried, 0, "r1", t0().Add(time.Hour), ErrStaleAttempt},
		{"index past the end", newJob(1), 1, "r1", t0(), ErrNotFound},
		{"negative index", newJob(1), -1, "r1", t0(), ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.job.ClaimTask(tt.index, testSpec(), tt.reqID, tt.now); !errors.Is(err, tt.want) {
				t.Fatalf("ClaimTask = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestClaimTaskIsIdempotent(t *testing.T) {
	j := claimed(t, 1)
	tr, err := j.ClaimTask(0, testSpec(), "r1", t0().Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !tr.Repeated {
		t.Error("Repeated = false")
	}
	if !reflect.DeepEqual(tr.Job, j) {
		t.Errorf("repeated claim changed the Job:\n got %+v\nwant %+v", tr.Job, j)
	}
	if a := tr.Attempt(); a.Number != 1 || !a.LeaseUntil.Equal(t0().Add(time.Minute)) {
		t.Errorf("Attempt = %+v", a)
	}
}

func TestHeartbeatTask(t *testing.T) {
	now := t0().Add(50 * time.Second)
	tr := mustTr(t)(claimed(t, 1).HeartbeatTask(0, testSpec(), 1, json.RawMessage(`{"page":3}`), now))
	a := tr.Attempt()
	if !a.LeaseUntil.Equal(now.Add(time.Minute)) {
		t.Errorf("LeaseUntil = %s", a.LeaseUntil)
	}
	if a.Heartbeat == nil || !a.Heartbeat.At.Equal(now) || string(a.Heartbeat.Payload) != `{"page":3}` {
		t.Fatalf("Heartbeat = %+v", a.Heartbeat)
	}

	// The extended Lease keeps the Attempt live past its first Lease.
	later := t0().Add(90 * time.Second)
	tr = mustTr(t)(tr.Job.HeartbeatTask(0, testSpec(), 1, json.RawMessage(`{"page":4}`), later))
	if p := tr.Attempt().Heartbeat; string(p.Payload) != `{"page":4}` || !p.At.Equal(later) {
		t.Errorf("replaced Heartbeat = %+v", p)
	}
	tr = mustTr(t)(tr.Job.HeartbeatTask(0, testSpec(), 1, nil, later))
	if tr.Attempt().Heartbeat != nil {
		t.Errorf("empty payload kept Heartbeat %+v", tr.Attempt().Heartbeat)
	}
	if !tr.Attempt().LeaseUntil.Equal(later.Add(time.Minute)) {
		t.Errorf("empty heartbeat did not extend the Lease: %s", tr.Attempt().LeaseUntil)
	}
}

func TestHeartbeatTaskRefusals(t *testing.T) {
	big := json.RawMessage(`"` + strings.Repeat("x", DefaultMaxHeartbeatBytes-1) + `"`)
	tests := []struct {
		name    string
		payload json.RawMessage
		attempt int
		now     time.Time
		want    error
	}{
		{"payload over the limit", big, 1, t0(), ErrResultTooLarge},
		{"other attempt", nil, 2, t0(), ErrStaleAttempt},
		{"lapsed lease", nil, 1, lapsed(), ErrStaleAttempt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := claimed(t, 1).HeartbeatTask(0, testSpec(), tt.attempt, tt.payload, tt.now); !errors.Is(err, tt.want) {
				t.Fatalf("HeartbeatTask = %v, want %v", err, tt.want)
			}
		})
	}
	at := json.RawMessage(`"` + strings.Repeat("x", DefaultMaxHeartbeatBytes-2) + `"`)
	if _, err := claimed(t, 1).HeartbeatTask(0, testSpec(), 1, at, t0()); err != nil {
		t.Errorf("payload at the limit: %v", err)
	}
}

func TestCompleteTask(t *testing.T) {
	now := t0().Add(10 * time.Second)
	tr := mustTr(t)(claimed(t, 2).CompleteTask(0, 1, json.RawMessage(`{"n":1}`), now))
	if a := tr.Attempt(); a.Outcome != OutcomeSucceeded || !a.Ended.Equal(now) || a.Error != "" {
		t.Errorf("Attempt = %+v", a)
	}
	if task := tr.Task(); task.State != TaskSucceeded || string(task.Result) != `{"n":1}` || !task.CompletedAt.Equal(now) {
		t.Errorf("Task = %+v", task)
	}
	next, ok := tr.Next()
	if !ok || next.Index != 1 || next.State != TaskPending || !next.Due.Equal(now) {
		t.Errorf("Next = %+v, %v", next, ok)
	}
	if tr.Job.State != JobRunning || !tr.Job.CompletedAt.IsZero() {
		t.Errorf("Job after the first of two Tasks = %+v", tr.Job)
	}

	end := now.Add(time.Minute - time.Nanosecond)
	j := must(t)(tr.Job.ClaimTask(1, testSpec(), "r2", now))
	tr = mustTr(t)(j.CompleteTask(1, 1, nil, end))
	if _, ok := tr.Next(); ok {
		t.Error("Next after the last Task reports a Task")
	}
	if tr.Job.State != JobSucceeded || !tr.Job.CompletedAt.Equal(end) {
		t.Errorf("Job after the last Task = %+v", tr.Job)
	}
	if tr.Task().Result != nil {
		t.Errorf("Result = %q, want none", tr.Task().Result)
	}
}

func TestCompleteTaskRefusals(t *testing.T) {
	big := json.RawMessage(`"` + strings.Repeat("x", DefaultMaxResultBytes-1) + `"`)
	done := must(t)(claimed(t, 1).CompleteTask(0, 1, nil, t0()))
	tests := []struct {
		name    string
		job     Job
		index   int
		attempt int
		result  json.RawMessage
		now     time.Time
		want    error
	}{
		{"result over the limit", claimed(t, 1), 0, 1, big, t0(), ErrResultTooLarge},
		{"second success report", done, 0, 1, nil, t0(), ErrStaleAttempt},
		{"other attempt", claimed(t, 1), 0, 2, nil, t0(), ErrStaleAttempt},
		{"lapsed lease", claimed(t, 1), 0, 1, nil, lapsed(), ErrStaleAttempt},
		{"pending task", newJob(1), 0, 1, nil, t0(), ErrStaleAttempt},
		{"index past the end", claimed(t, 1), 1, 1, nil, t0(), ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.job.CompleteTask(tt.index, tt.attempt, tt.result, tt.now); !errors.Is(err, tt.want) {
				t.Fatalf("CompleteTask = %v, want %v", err, tt.want)
			}
		})
	}
	atLimit := json.RawMessage(`"` + strings.Repeat("x", DefaultMaxResultBytes-2) + `"`)
	if tr, err := claimed(t, 1).CompleteTask(0, 1, atLimit, t0()); err != nil || len(tr.Task().Result) != DefaultMaxResultBytes {
		t.Errorf("CompleteTask with a result of exactly %d bytes = %v, want it kept", DefaultMaxResultBytes, err)
	}
}

func TestRetryTask(t *testing.T) {
	now := t0().Add(20 * time.Second)
	tests := []struct {
		name       string
		retryAfter time.Duration
		wantDue    time.Time
	}{
		{"backoff", 0, now.Add(10 * time.Second)},
		{"negative retry after reads as none", -time.Second, now.Add(10 * time.Second)},
		{"retry after overrides backoff", 3 * time.Hour, now.Add(3 * time.Hour)},
		{"retry after just below the cap", MaxBackoff - time.Nanosecond, now.Add(MaxBackoff - time.Nanosecond)},
		{"retry after at the cap", MaxBackoff, now.Add(MaxBackoff)},
		{"retry after just above the cap is capped", MaxBackoff + time.Nanosecond, now.Add(MaxBackoff)},
		{"retry after far above the cap is capped", 48 * time.Hour, now.Add(MaxBackoff)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := mustTr(t)(claimed(t, 1).RetryTask(0, testSpec(), 1, tt.retryAfter, "boom", now))
			if a := tr.Attempt(); a.Outcome != OutcomeRetried || a.Error != "boom" || !a.Ended.Equal(now) {
				t.Errorf("Attempt = %+v", a)
			}
			if task := tr.Task(); task.State != TaskPending || !task.Due.Equal(tt.wantDue) || !task.CompletedAt.IsZero() {
				t.Errorf("Task = %+v, want pending due %s", task, tt.wantDue)
			}
			if tr.Job.State != JobRunning {
				t.Errorf("Job = %q, want running", tr.Job.State)
			}
		})
	}
}

func TestExhaustion(t *testing.T) {
	spec := testSpec()
	// secondAttempt is a Job whose Task has failed attempt 1 and holds attempt 2, the last.
	secondAttempt := func(t *testing.T) Job {
		t.Helper()
		j := must(t)(claimed(t, 2).RetryTask(0, spec, 1, 0, "first", t0()))
		return must(t)(j.ClaimTask(0, spec, "r2", t0().Add(10*time.Second)))
	}
	at := t0().Add(20 * time.Second)
	tests := []struct {
		name        string
		run         func(Job) (Transition, error)
		now         time.Time
		wantOutcome AttemptOutcome
	}{
		{"by retry", func(j Job) (Transition, error) { return j.RetryTask(0, spec, 2, time.Second, "second", at) }, at, OutcomeFailed},
		{"by timeout", func(j Job) (Transition, error) { return j.TimeOutTask(0, spec, 2, t0().Add(2*time.Minute)) }, t0().Add(2 * time.Minute), OutcomeTimedOut},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := mustTr(t)(tt.run(secondAttempt(t)))
			if a := tr.Attempt(); a.Number != 2 || a.Outcome != tt.wantOutcome || !a.Ended.Equal(tt.now) {
				t.Errorf("Attempt = %+v, want outcome %q", a, tt.wantOutcome)
			}
			if task := tr.Task(); task.State != TaskFailed || !task.CompletedAt.Equal(tt.now) {
				t.Errorf("Task = %+v", task)
			}
			if tr.Job.State != JobFailed || !tr.Job.CompletedAt.Equal(tt.now) {
				t.Errorf("Job = %+v", tr.Job)
			}
			if tr.Job.Tasks[1].State != TaskWaiting {
				t.Errorf("next Task = %q, want waiting", tr.Job.Tasks[1].State)
			}
		})
	}
}

func TestDefaultMaxAttempts(t *testing.T) {
	j := newJob(1)
	for n := 1; n <= DefaultMaxAttempts; n++ {
		j = must(t)(j.ClaimTask(0, TaskSpec{}, "", j.Tasks[0].Due))
		j = must(t)(j.RetryTask(0, TaskSpec{}, n, 0, "boom", j.Tasks[0].Attempts[n-1].Started))
	}
	if j.State != JobFailed || len(j.Tasks[0].Attempts) != DefaultMaxAttempts {
		t.Errorf("after %d retries: Job %q with %d attempts", DefaultMaxAttempts, j.State, len(j.Tasks[0].Attempts))
	}
}

func TestFailTask(t *testing.T) {
	now := t0().Add(time.Second)
	tr := mustTr(t)(claimed(t, 2).FailTask(0, 1, "bad input", now))
	if a := tr.Attempt(); a.Outcome != OutcomeFailed || a.Error != "bad input" || !a.Ended.Equal(now) {
		t.Errorf("Attempt = %+v", a)
	}
	if task := tr.Task(); task.State != TaskFailed || !task.CompletedAt.Equal(now) {
		t.Errorf("Task = %+v", task)
	}
	if tr.Job.State != JobFailed || !tr.Job.CompletedAt.Equal(now) {
		t.Errorf("Job = %+v", tr.Job)
	}
	if _, ok := tr.Next(); ok {
		t.Error("Next after a failure reports a Task")
	}
}

func TestTimeOutTask(t *testing.T) {
	now := lapsed()
	tr := mustTr(t)(claimed(t, 1).TimeOutTask(0, testSpec(), 1, now))
	if a := tr.Attempt(); a.Outcome != OutcomeTimedOut || !a.Ended.Equal(now) {
		t.Errorf("Attempt = %+v", a)
	}
	if task := tr.Task(); task.State != TaskPending || !task.Due.Equal(now.Add(10*time.Second)) {
		t.Errorf("Task = %+v, want pending due now+10s", task)
	}
	if tr.Job.State != JobRunning {
		t.Errorf("Job = %q, want running", tr.Job.State)
	}
	// The timed out Task is claimable again once due, as attempt 2.
	again := mustTr(t)(tr.Job.ClaimTask(0, testSpec(), "r2", now.Add(10*time.Second)))
	if again.Attempt().Number != 2 {
		t.Errorf("claim after timeout = attempt %d", again.Attempt().Number)
	}
}

// TestLeaseLapsesAtLeaseUntil settles the Attempt at the instant its Lease runs out, when the
// lease Wake-up is due: TimeOutTask succeeds and every report of the Attempt is stale.
func TestLeaseLapsesAtLeaseUntil(t *testing.T) {
	at := t0().Add(time.Minute)
	if got := claimed(t, 1).Tasks[0].Attempts[0].LeaseUntil; !got.Equal(at) {
		t.Fatalf("LeaseUntil = %s, want %s", got, at)
	}
	if _, err := claimed(t, 1).TimeOutTask(0, testSpec(), 1, at); err != nil {
		t.Errorf("TimeOutTask at LeaseUntil = %v", err)
	}
	if _, err := claimed(t, 1).HeartbeatTask(0, testSpec(), 1, nil, at); !errors.Is(err, ErrStaleAttempt) {
		t.Errorf("HeartbeatTask at LeaseUntil = %v, want %v", err, ErrStaleAttempt)
	}
	if _, err := claimed(t, 1).CompleteTask(0, 1, nil, at); !errors.Is(err, ErrStaleAttempt) {
		t.Errorf("CompleteTask at LeaseUntil = %v, want %v", err, ErrStaleAttempt)
	}
}

func TestTimeOutTaskRefusals(t *testing.T) {
	tests := []struct {
		name    string
		job     Job
		attempt int
		now     time.Time
		want    error
	}{
		{"live lease", claimed(t, 1), 1, t0().Add(time.Minute - time.Nanosecond), ErrLeased},
		{"other attempt", claimed(t, 1), 2, lapsed(), ErrStaleAttempt},
		{"pending task", newJob(1), 1, lapsed(), ErrStaleAttempt},
		{"already timed out", must(t)(claimed(t, 1).TimeOutTask(0, testSpec(), 1, lapsed())), 1, lapsed(), ErrStaleAttempt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.job.TimeOutTask(0, testSpec(), tt.attempt, tt.now); !errors.Is(err, tt.want) {
				t.Fatalf("TimeOutTask = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestStaleAttemptOnEveryWrite fences each write on the attempt it names: a report for a closed
// Attempt, for another number, or for a Task that is not executing is refused.
func TestStaleAttemptOnEveryWrite(t *testing.T) {
	spec := testSpec()
	writes := map[string]func(Job, int) (Transition, error){
		"heartbeat": func(j Job, n int) (Transition, error) { return j.HeartbeatTask(0, spec, n, nil, t0()) },
		"complete":  func(j Job, n int) (Transition, error) { return j.CompleteTask(0, n, nil, t0()) },
		"retry":     func(j Job, n int) (Transition, error) { return j.RetryTask(0, spec, n, 0, "x", t0()) },
		"fail":      func(j Job, n int) (Transition, error) { return j.FailTask(0, n, "x", t0()) },
		"timeout":   func(j Job, n int) (Transition, error) { return j.TimeOutTask(0, spec, n, lapsed()) },
	}
	// reclaimed holds attempt 2 open after attempt 1 was retried.
	reclaimed := must(t)(must(t)(claimed(t, 1).RetryTask(0, spec, 1, time.Nanosecond, "x", t0())).
		ClaimTask(0, spec, "r2", t0().Add(time.Nanosecond)))
	states := []struct {
		name    string
		job     Job
		attempt int
	}{
		{"earlier attempt", reclaimed, 1},
		{"later attempt", claimed(t, 1), 2},
		{"retried, pending", must(t)(claimed(t, 1).RetryTask(0, spec, 1, 0, "x", t0())), 1},
		{"succeeded", must(t)(claimed(t, 1).CompleteTask(0, 1, nil, t0())), 1},
		{"failed", must(t)(claimed(t, 1).FailTask(0, 1, "x", t0())), 1},
		{"waiting", newJob(1), 0},
	}
	for name, write := range writes {
		for _, s := range states {
			t.Run(name+"/"+s.name, func(t *testing.T) {
				if _, err := write(s.job, s.attempt); !errors.Is(err, ErrStaleAttempt) {
					t.Fatalf("= %v, want ErrStaleAttempt", err)
				}
			})
		}
	}
}

func TestNextTaskIsDueOnlyAfterSuccess(t *testing.T) {
	spec := testSpec()
	j := claimed(t, 2)
	if _, err := j.ClaimTask(1, spec, "r9", t0().Add(time.Hour)); !errors.Is(err, ErrConflict) {
		t.Fatalf("claim of the second Task while the first executes = %v, want ErrConflict", err)
	}
	r := must(t)(j.RetryTask(0, spec, 1, 0, "x", t0()))
	if r.Tasks[1].State != TaskWaiting {
		t.Fatalf("second Task after a retry = %q, want waiting", r.Tasks[1].State)
	}
	if _, err := r.ClaimTask(1, spec, "r9", t0().Add(time.Hour)); !errors.Is(err, ErrConflict) {
		t.Fatalf("claim of the second Task after a retry = %v, want ErrConflict", err)
	}
	done := must(t)(j.CompleteTask(0, 1, nil, t0()))
	if _, err := done.ClaimTask(1, spec, "r9", t0()); err != nil {
		t.Fatalf("claim of the second Task after the first succeeded = %v", err)
	}
}

func TestMultiTaskJobCompletes(t *testing.T) {
	spec := testSpec()
	j := newJob(3)
	now := t0()
	for i := range 3 {
		j = must(t)(j.ClaimTask(i, spec, "", now))
		now = now.Add(time.Second)
		j = must(t)(j.CompleteTask(i, 1, json.RawMessage(`true`), now))
		if want := map[bool]JobState{true: JobSucceeded, false: JobRunning}[i == 2]; j.State != want {
			t.Fatalf("after Task %d: Job %q, want %q", i, j.State, want)
		}
	}
	if !j.StartedAt.Equal(t0()) || !j.CompletedAt.Equal(now) {
		t.Errorf("Job StartedAt %s, CompletedAt %s", j.StartedAt, j.CompletedAt)
	}
	for _, task := range j.Tasks {
		if task.State != TaskSucceeded || len(task.Attempts) != 1 {
			t.Errorf("Task %d = %q with %d attempts", task.Index, task.State, len(task.Attempts))
		}
	}
}

func TestBackoffDelay(t *testing.T) {
	custom := Backoff{Initial: 10 * time.Second, Factor: 3, Max: time.Minute}
	tests := []struct {
		name    string
		b       Backoff
		attempt int
		want    time.Duration
	}{
		{"default first", Backoff{}, 1, time.Second},
		{"default second", Backoff{}, 2, 2 * time.Second},
		{"default fifth", Backoff{}, 5, 16 * time.Second},
		{"default capped", Backoff{}, 10, 5 * time.Minute},
		{"default far past the cap", Backoff{}, 10000, 5 * time.Minute},
		{"attempt below one", Backoff{}, 0, time.Second},
		{"custom first", custom, 1, 10 * time.Second},
		{"custom second", custom, 2, 30 * time.Second},
		{"custom capped", custom, 3, time.Minute},
		{"factor one is constant", Backoff{Initial: 7 * time.Second, Factor: 1}, 9, 7 * time.Second},
		{"initial above max", Backoff{Initial: time.Hour, Max: time.Minute}, 1, time.Minute},
		{"only max set", Backoff{Max: 3 * time.Second}, 3, 3 * time.Second},
		// float64 rounds 2^53+1 to 2^53, so a delay that reaches Max is Max itself, not the
		// product converted back.
		{"reaching an unrepresentable max", Backoff{Initial: 1<<53 + 1, Factor: 1, Max: 1<<53 + 1}, 1, 1<<53 + 1},
	}
	for _, tt := range tests {
		if got := tt.b.Delay(tt.attempt); got != tt.want {
			t.Errorf("%s: Delay(%d) = %s, want %s", tt.name, tt.attempt, got, tt.want)
		}
	}
	if DefaultBackoff().Delay(4) != (Backoff{}).Delay(4) {
		t.Error("DefaultBackoff differs from the zero Backoff")
	}
}

// TestTransitionsArePure checks that no transition changes its receiver, and that the returned
// Job shares no memory with it.
func TestTransitionsArePure(t *testing.T) {
	spec := testSpec()
	withHeartbeat := must(t)(claimed(t, 2).HeartbeatTask(0, spec, 1, json.RawMessage(`{"a":1}`), t0()))
	tests := map[string]struct {
		job Job
		run func(Job) (Transition, error)
	}{
		"claim":     {newJob(2), func(j Job) (Transition, error) { return j.ClaimTask(0, spec, "r1", t0()) }},
		"heartbeat": {withHeartbeat, func(j Job) (Transition, error) { return j.HeartbeatTask(0, spec, 1, json.RawMessage(`{"a":2}`), t0()) }},
		"complete":  {withHeartbeat, func(j Job) (Transition, error) { return j.CompleteTask(0, 1, json.RawMessage(`1`), t0()) }},
		"retry":     {withHeartbeat, func(j Job) (Transition, error) { return j.RetryTask(0, spec, 1, 0, "x", t0()) }},
		"fail":      {withHeartbeat, func(j Job) (Transition, error) { return j.FailTask(0, 1, "x", t0()) }},
		"timeout":   {withHeartbeat, func(j Job) (Transition, error) { return j.TimeOutTask(0, spec, 1, lapsed()) }},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			before := tt.job.clone()
			tr := mustTr(t)(tt.run(tt.job))
			if !reflect.DeepEqual(tt.job, before) {
				t.Fatalf("receiver changed:\n got %+v\nwant %+v", tt.job, before)
			}
			// Writing through every reference the result holds leaves the receiver as it was.
			for i := range tr.Job.Tasks {
				task := &tr.Job.Tasks[i]
				task.State = "scribbled"
				for k := range task.Result {
					task.Result[k] = 'x'
				}
				for k := range task.Attempts {
					task.Attempts[k].Number = -1
					if hb := task.Attempts[k].Heartbeat; hb != nil {
						hb.At = time.Time{}
						for b := range hb.Payload {
							hb.Payload[b] = 'x'
						}
					}
				}
			}
			if !reflect.DeepEqual(tt.job, before) {
				t.Fatalf("result aliases the receiver:\n got %+v\nwant %+v", tt.job, before)
			}
		})
	}
}

// TestReportedBytesAreCopied keeps a caller's later write to its buffer out of the Job.
func TestReportedBytesAreCopied(t *testing.T) {
	result := []byte(`"ok"`)
	tr := mustTr(t)(claimed(t, 1).CompleteTask(0, 1, result, t0()))
	payload := []byte(`"hb"`)
	hb := mustTr(t)(claimed(t, 1).HeartbeatTask(0, testSpec(), 1, payload, t0()))
	result[1], payload[1] = 'X', 'X'
	if string(tr.Task().Result) != `"ok"` || string(hb.Attempt().Heartbeat.Payload) != `"hb"` {
		t.Errorf("Result %s, Heartbeat %s", tr.Task().Result, hb.Attempt().Heartbeat.Payload)
	}
}

func TestErrorIsTruncatedOnARuneBoundary(t *testing.T) {
	// "é" is two bytes, so an odd MaxErrorBytes cut lands inside a rune.
	long := strings.Repeat("é", MaxErrorBytes)
	want := strings.Repeat("é", MaxErrorBytes/2)
	now := t0().Add(time.Second)
	if got := mustTr(t)(claimed(t, 1).FailTask(0, 1, long, now)).Attempt().Error; got != want {
		t.Errorf("FailTask error has %d bytes, want %d", len(got), len(want))
	}
	if got := mustTr(t)(claimed(t, 1).RetryTask(0, testSpec(), 1, 0, long, now)).Attempt().Error; got != want {
		t.Errorf("RetryTask error has %d bytes, want %d", len(got), len(want))
	}
	odd := "x" + strings.Repeat("é", MaxErrorBytes)
	got := mustTr(t)(claimed(t, 1).FailTask(0, 1, odd, now)).Attempt().Error
	if !utf8.ValidString(got) || len(got) != MaxErrorBytes-1 {
		t.Errorf("odd cut: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
}

func TestTruncateErrorBounds(t *testing.T) {
	exact := strings.Repeat("x", MaxErrorBytes)
	if got := truncateError(exact); got != exact {
		t.Errorf("truncateError of exactly %d bytes cut it to %d", MaxErrorBytes, len(got))
	}
	// A message of continuation bytes has no rune start to back up to, so the cut reaches 0.
	if got := truncateError(strings.Repeat("\x80", MaxErrorBytes+1)); got != "" {
		t.Errorf("truncateError with no rune start = %d bytes, want none", len(got))
	}
}
