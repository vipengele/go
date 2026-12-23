// Package storetest is the conformance suite of a core.Store. An adapter's test calls Run with a
// factory, and the suite checks that the adapter keeps the Store contract: atomic, fenced writes
// that save what the transitions of core.Job return.
//
// Time comes from a manual clock that each case moves itself, so the suite never sleeps.
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/jobs/core"
)

// Run runs every case of the suite against the Store newStore returns. newStore is called once
// per case and returns an empty Store; the cases run one after another and use identifiers unique
// to the case, so the factory may return the same Store emptied each time.
func Run(t *testing.T, newStore func(t *testing.T) core.Store) {
	t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	cases := []struct {
		name string
		run  func(*env)
	}{
		{"CreateJob", testCreateJob},
		{"CreateJobDuplicateKey", testCreateJobDuplicateKey},
		{"CreateJobDuplicateKeyAndSpecID", testCreateJobDuplicateKeyAndSpecID},
		{"CreateJobDuplicateSpecID", testCreateJobDuplicateSpecID},
		{"CreateJobGeneratedKey", testCreateJobGeneratedKey},
		{"CorrelationID", testCorrelationID},
		{"ListJobs", testListJobs},
		{"ClaimExclusive", testClaimExclusive},
		{"ClaimRepeated", testClaimRepeated},
		{"ClaimPreviousHeartbeat", testClaimPreviousHeartbeat},
		{"ClaimOutcomes", testClaimOutcomes},
		{"StaleAttempt", testStaleAttempt},
		{"Heartbeat", testHeartbeat},
		{"Complete", testComplete},
		{"Retry", testRetry},
		{"Fail", testFail},
		{"Result", testResult},
		{"NextTaskDueAfterSuccess", testNextTaskDueAfterSuccess},
		{"TimeOut", testTimeOut},
		{"ReplaceTaskWakeup", testReplaceTaskWakeup},
		{"ListOverdueTasks", testListOverdueTasks},
		{"Rollback", testRollback},
		{"Namespace", testNamespace},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.run(&env{
				t:   t,
				ctx: t.Context(),
				s:   newStore(t),
				clk: clocktest.New(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)),
				id:  strings.ReplaceAll(t.Name(), "/", "."),
			})
		})
	}
}

// The Task spec every case uses: a one-minute Lease, two attempts and a 10s, x2, 1m backoff.
const (
	namespace   = "ns-a"
	kind        = "kind-a"
	timeout     = time.Minute
	maxAttempts = 2
	backoff     = 10 * time.Second
)

// env is the state of one case.
type env struct {
	t   *testing.T
	ctx context.Context
	s   core.Store
	clk *clocktest.Manual
	id  string // prefix of every identifier the case creates
	n   int64  // last identifier and Wake-up sequence number handed out
}

// next returns a sequence number the case has not used.
func (e *env) next() int64 {
	e.n++
	return e.n
}

// newID returns an identifier no other case or call uses.
func (e *env) newID(kind string) string {
	return fmt.Sprintf("%s.%s%d", e.id, kind, e.next())
}

func (e *env) now() time.Time { return e.clk.Now() }

func taskSpec() core.TaskSpec {
	return core.TaskSpec{
		Namespace:   namespace,
		Kind:        kind,
		Payload:     json.RawMessage(`{"n":1}`),
		Timeout:     timeout,
		MaxAttempts: maxAttempts,
		Backoff:     core.Backoff{Initial: backoff, Factor: 2, Max: time.Minute},
	}
}

// spec returns a Job spec of n Tasks with a unique ID and key.
func (e *env) spec(n int) core.JobSpec {
	spec := core.JobSpec{ID: e.newID("spec"), Name: "job", Key: e.newID("key")}
	for range n {
		spec.Tasks = append(spec.Tasks, taskSpec())
	}
	return spec
}

// create creates a Job of spec, its first Task due now with a Wake-up at now.
func (e *env) create(spec core.JobSpec) core.Job {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	j, err := e.s.CreateJob(e.ctx, core.CreateJobInput{
		JobID: e.newID("job"), Spec: spec, Due: e.now(),
		WakeSeq: e.next(), WakeHandle: "h", WakeAt: e.now(), Now: e.now(),
	})
	if err != nil {
		e.t.Fatalf("CreateJob: %v", err)
	}
	return j
}

func (e *env) get(id string) core.Job {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	j, err := e.s.GetJob(e.ctx, id)
	if err != nil {
		e.t.Fatalf("GetJob(%q): %v", id, err)
	}
	return j
}

// claimInput is a claim of the Task at index carrying the Task's current WakeSeq.
func (e *env) claimInput(jobID string, index int) core.ClaimTaskInput {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	return core.ClaimTaskInput{
		JobID: jobID, Index: index, ClaimRequestID: e.newID("claim"),
		Sequence: e.get(jobID).Tasks[index].WakeSeq, Namespace: namespace,
		WakeSeq: e.next(), WakeHandle: "lease", WakeAt: e.now().Add(timeout), Now: e.now(),
	}
}

// claim claims the Task at index, which has to be granted.
func (e *env) claim(jobID string, index int) core.ClaimResult {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	res, err := e.s.ClaimTask(e.ctx, e.claimInput(jobID, index))
	if err != nil || res.Outcome != core.ClaimGranted {
		e.t.Fatalf("ClaimTask = %q, %v; want granted", res.Outcome, err)
	}
	return res
}

// seq returns the current WakeSeq of the Task at index.
func (e *env) seq(jobID string, index int) int64 {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	return e.get(jobID).Tasks[index].WakeSeq
}

// complete completes the open Attempt of the Task at index with result.
func (e *env) complete(jobID string, index, attempt int, result json.RawMessage) core.Transition {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	tr, err := e.s.CompleteTask(e.ctx, core.CompleteTaskInput{
		JobID: jobID, Index: index, Attempt: attempt, Sequence: e.seq(jobID, index), Result: result,
		WakeSeq: e.next(), WakeHandle: "next", WakeAt: e.now(), Now: e.now(),
	})
	if err != nil {
		e.t.Fatalf("CompleteTask: %v", err)
	}
	return tr
}

// retry retries the open Attempt of the Task at index after retryAfter.
func (e *env) retry(jobID string, index, attempt int, retryAfter time.Duration) core.Transition {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	tr, err := e.s.RetryTask(e.ctx, core.RetryTaskInput{
		JobID: jobID, Index: index, Attempt: attempt, Sequence: e.seq(jobID, index),
		RetryAfter: retryAfter, Error: "boom",
		WakeSeq: e.next(), WakeHandle: "retry", WakeAt: e.now().Add(retryAfter), Now: e.now(),
	})
	if err != nil {
		e.t.Fatalf("RetryTask: %v", err)
	}
	return tr
}

// unchanged fails the case when the stored Job differs from before, naming the step as what.
func (e *env) unchanged(what string, before core.Job) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	if after := e.get(before.ID); !reflect.DeepEqual(after, before) {
		e.t.Errorf("%s: job changed:\n got %+v\nwant %+v", what, after, before)
	}
}

func (e *env) wantErr(what string, err, target error) {
	e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
	if !errors.Is(err, target) {
		e.t.Errorf("%s: error = %v, want %v", what, err, target)
	}
}

// jsonEqual reports whether a and b hold the same JSON value, whatever their formatting.
func jsonEqual(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

func testCreateJob(e *env) {
	spec := e.spec(2)
	j := e.create(spec)
	if j.State != core.JobPending || !j.Created.Equal(e.now()) || j.SpecID != spec.ID {
		e.t.Errorf("job = %+v, want pending, created now, of spec %q", j, spec.ID)
	}
	if len(j.Tasks) != 2 || j.Tasks[0].State != core.TaskPending || j.Tasks[1].State != core.TaskWaiting {
		e.t.Fatalf("tasks = %+v, want pending then waiting", j.Tasks)
	}
	if t := j.Tasks[0]; t.WakeSeq == 0 || t.WakeHandle != "h" || !t.WakeAt.Equal(e.now()) || !t.Due.Equal(e.now()) {
		e.t.Errorf("first task = %+v, want its Wake-up and due now", t)
	}

	j.Tasks[0].State = core.TaskFailed
	if got := e.get(j.ID); got.Tasks[0].State != core.TaskPending {
		e.t.Errorf("a change to the returned job reached the store: task is %s", got.Tasks[0].State)
	}

	got, err := e.s.GetJobSpec(e.ctx, spec.ID)
	if err != nil || got.Key != spec.Key || got.Name != spec.Name || len(got.Tasks) != 2 || !jsonEqual(got.Tasks[0].Payload, spec.Tasks[0].Payload) {
		e.t.Errorf("GetJobSpec = %+v, %v; want %+v", got, err, spec)
	}
	_, err = e.s.GetJob(e.ctx, e.newID("missing"))
	e.wantErr("GetJob of a missing job", err, core.ErrNotFound)
	_, err = e.s.GetJobSpec(e.ctx, e.newID("missing"))
	e.wantErr("GetJobSpec of a missing spec", err, core.ErrNotFound)
}

func testCreateJobDuplicateKey(e *env) {
	spec := e.spec(1)
	key := spec.Key
	first := e.create(spec)
	dup := e.spec(1)
	dup.Key = key
	var err error
	second := e.newID("job")
	_, err = e.s.CreateJob(e.ctx, core.CreateJobInput{JobID: second, Spec: dup, Due: e.now(), WakeSeq: e.next(), Now: e.now()})

	var dupErr *core.DuplicateKeyError
	if !errors.As(err, &dupErr) || dupErr.Key != key || dupErr.JobID != first.ID {
		e.t.Fatalf("CreateJob with a taken key: error = %v, want a DuplicateKeyError naming %q", err, first.ID)
	}
	e.wantErr("CreateJob with a taken key", err, core.ErrConflict)
	_, err = e.s.GetJob(e.ctx, second)
	e.wantErr("GetJob of the refused job", err, core.ErrNotFound)
	_, err = e.s.GetJobSpec(e.ctx, dup.ID)
	e.wantErr("GetJobSpec of the refused spec", err, core.ErrNotFound)
}

func testCreateJobDuplicateKeyAndSpecID(e *env) {
	spec := e.spec(1)
	first := e.create(spec)
	dup := e.spec(1)
	dup.ID = spec.ID
	dup.Key = spec.Key
	second := e.newID("job")
	_, err := e.s.CreateJob(e.ctx, core.CreateJobInput{JobID: second, Spec: dup, Due: e.now(), WakeSeq: e.next(), Now: e.now()})

	var dupErr *core.DuplicateKeyError
	if !errors.As(err, &dupErr) || dupErr.Key != spec.Key || dupErr.JobID != first.ID {
		e.t.Fatalf("CreateJob with a taken key and spec id: error = %v, want a DuplicateKeyError naming %q", err, first.ID)
	}
	e.wantErr("CreateJob with a taken key and spec id", err, core.ErrConflict)
	_, err = e.s.GetJob(e.ctx, second)
	e.wantErr("GetJob of the refused job", err, core.ErrNotFound)
	got, err := e.s.GetJobSpec(e.ctx, spec.ID)
	if err != nil {
		e.t.Fatalf("GetJobSpec(%q): %v", spec.ID, err)
	}
	if !reflect.DeepEqual(got, spec) {
		e.t.Errorf("spec replaced:\n got %+v\nwant %+v", got, spec)
	}
	e.unchanged("CreateJob with a taken key and spec id", first)
}

func testCreateJobDuplicateSpecID(e *env) {
	spec := e.spec(1)
	first := e.create(spec)
	dup := e.spec(1)
	dup.ID = spec.ID
	second := e.newID("job")
	_, err := e.s.CreateJob(e.ctx, core.CreateJobInput{JobID: second, Spec: dup, Due: e.now(), WakeSeq: e.next(), Now: e.now()})
	e.wantErr("CreateJob with a taken spec id", err, core.ErrConflict)

	_, err = e.s.GetJob(e.ctx, second)
	e.wantErr("GetJob of the refused job", err, core.ErrNotFound)
	got, err := e.s.GetJobSpec(e.ctx, spec.ID)
	if err != nil {
		e.t.Fatalf("GetJobSpec(%q): %v", spec.ID, err)
	}
	if !reflect.DeepEqual(got, spec) {
		e.t.Errorf("spec replaced:\n got %+v\nwant %+v", got, spec)
	}
	e.unchanged("CreateJob with a taken spec id", first)
}

func testCreateJobGeneratedKey(e *env) {
	keys := map[string]bool{}
	for range 2 {
		spec := e.spec(1)
		spec.Key = ""
		got, err := e.s.GetJobSpec(e.ctx, e.create(spec).SpecID)
		if err != nil {
			e.t.Fatalf("GetJobSpec: %v", err)
		}
		if got.Key == "" || keys[got.Key] {
			e.t.Errorf("generated key %q is empty or not unique", got.Key)
		}
		keys[got.Key] = true
	}
}

func testCorrelationID(e *env) {
	const id = "req-1.a_B"
	for _, want := range []string{id, ""} {
		spec := e.spec(1)
		spec.Tags = []string{"run:" + e.newID("tag")}
		j, err := e.s.CreateJob(e.ctx, core.CreateJobInput{
			JobID: e.newID("job"), Spec: spec, CorrelationID: want, Due: e.now(),
			WakeSeq: e.next(), WakeHandle: "h", WakeAt: e.now(), Now: e.now(),
		})
		if err != nil {
			e.t.Fatalf("CreateJob with correlation id %q: %v", want, err)
		}
		check := func(step string, got core.Job) {
			e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
			if got.CorrelationID != want {
				e.t.Errorf("%s: correlation id = %q, want %q", step, got.CorrelationID, want)
			}
		}
		check("create", j)
		check("read", e.get(j.ID))
		page, err := e.s.ListJobs(e.ctx, core.JobFilter{Tags: spec.Tags})
		if err != nil || len(page.Jobs) != 1 {
			e.t.Fatalf("ListJobs = %+v, %v; want the job", page, err)
		}
		check("list", page.Jobs[0])
		check("claim", e.claim(j.ID, 0).Transition.Job)
		check("retry", e.retry(j.ID, 0, 1, 0).Job)
		check("read after retry", e.get(j.ID))
	}

	refused := e.newID("job")
	_, err := e.s.CreateJob(e.ctx, core.CreateJobInput{JobID: refused, Spec: e.spec(1), CorrelationID: "a b", Due: e.now(), WakeSeq: e.next(), Now: e.now()})
	e.wantErr("CreateJob with an invalid correlation id", err, core.ErrInvalid)
	_, err = e.s.GetJob(e.ctx, refused)
	e.wantErr("GetJob of the refused job", err, core.ErrNotFound)
}

func testListJobs(e *env) {
	run := "run:" + e.newID("tag")
	mk := func(name, ns string, tags ...string) core.Job {
		spec := e.spec(1)
		spec.Name = name
		spec.Tags = append(tags, run)
		spec.Tasks[0].Namespace = ns
		j := e.create(spec)
		e.clk.Advance(time.Second)
		return j
	}
	a := mk("alpha", namespace, "team:x", "env:prod")
	b := mk("beta", "ns-b", "team:x")
	c := mk("gamma", namespace, "env:prod")
	e.claim(a.ID, 0)

	ids := func(f core.JobFilter) []string {
		e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
		page, err := e.s.ListJobs(e.ctx, f)
		if err != nil {
			e.t.Fatalf("ListJobs(%+v): %v", f, err)
		}
		var got []string
		for _, j := range page.Jobs {
			got = append(got, j.ID)
		}
		return got
	}
	for _, tc := range []struct {
		name   string
		filter core.JobFilter
		want   []string
	}{
		{"all, newest first", core.JobFilter{Tags: []string{run}}, []string{c.ID, b.ID, a.ID}},
		{"one tag", core.JobFilter{Tags: []string{run, "team:x"}}, []string{b.ID, a.ID}},
		{"every tag", core.JobFilter{Tags: []string{run, "team:x", "env:prod"}}, []string{a.ID}},
		{"no match", core.JobFilter{Tags: []string{run, "team:y"}}, nil},
		{"state", core.JobFilter{Tags: []string{run}, State: core.JobRunning}, []string{a.ID}},
		{"namespace", core.JobFilter{Tags: []string{run}, Namespace: "ns-b"}, []string{b.ID}},
		{"name", core.JobFilter{Tags: []string{run}, Name: "gamma"}, []string{c.ID}},
		{"created range", core.JobFilter{Tags: []string{run}, From: b.Created, To: c.Created}, []string{b.ID}},
	} {
		if got := ids(tc.filter); !reflect.DeepEqual(got, tc.want) {
			e.t.Errorf("%s: ListJobs = %v, want %v", tc.name, got, tc.want)
		}
	}

	first, err := e.s.ListJobs(e.ctx, core.JobFilter{Tags: []string{run}, Limit: 2})
	if err != nil || len(first.Jobs) != 2 || first.Jobs[0].ID != c.ID || first.Jobs[1].ID != b.ID || first.NextCursor == "" {
		e.t.Fatalf("first page = %+v, %v; want %s, %s and a cursor", first, err, c.ID, b.ID)
	}
	second, err := e.s.ListJobs(e.ctx, core.JobFilter{Tags: []string{run}, Limit: 2, Cursor: first.NextCursor})
	if err != nil || len(second.Jobs) != 1 || second.Jobs[0].ID != a.ID || second.NextCursor != "" {
		e.t.Errorf("second page = %+v, %v; want %s and no cursor", second, err, a.ID)
	}
}

func testClaimExclusive(e *env) {
	j := e.create(e.spec(1))
	const n = 16
	inputs := make([]core.ClaimTaskInput, n)
	for i := range inputs {
		inputs[i] = e.claimInput(j.ID, 0)
	}
	outcomes := make([]core.ClaimOutcome, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range inputs {
		wg.Go(func() {
			res, err := e.s.ClaimTask(e.ctx, inputs[i])
			outcomes[i], errs[i] = res.Outcome, err
		})
	}
	wg.Wait()

	granted := 0
	for i := range outcomes {
		switch {
		case errs[i] != nil:
			e.t.Errorf("claim %d: %v", i, errs[i])
		case outcomes[i] == core.ClaimGranted:
			granted++
		case outcomes[i] != core.ClaimStale && outcomes[i] != core.ClaimLeased:
			// A granted claim records the Wake-up at its Lease expiry, so a loser that carries the
			// earlier sequence number is stale; one fenced on the Lease alone is leased.
			e.t.Errorf("claim %d = %q, want granted, stale or leased", i, outcomes[i])
		}
	}
	if granted != 1 {
		e.t.Errorf("%d claims granted, want exactly 1", granted)
	}
	if got := e.get(j.ID).Tasks[0].Attempts; len(got) != 1 {
		e.t.Errorf("task has %d attempts, want 1", len(got))
	}
}

func testClaimRepeated(e *env) {
	j := e.create(e.spec(1))
	in := e.claimInput(j.ID, 0)
	first, err := e.s.ClaimTask(e.ctx, in)
	if err != nil || first.Outcome != core.ClaimGranted || !first.Recorded || first.Transition.Repeated {
		e.t.Fatalf("first claim = %+v, %v; want granted and recorded", first, err)
	}
	if a := first.Transition.Attempt(); a.Number != 1 || a.ClaimRequestID != in.ClaimRequestID {
		e.t.Errorf("first claim attempt = %+v, want number 1 with the claim request id", a)
	}
	stored := e.get(j.ID)

	e.clk.Advance(time.Second)
	again := in
	again.Sequence = e.next()
	again.WakeSeq = e.next()
	again.Now = e.now()
	repeat, err := e.s.ClaimTask(e.ctx, again)
	if err != nil || repeat.Outcome != core.ClaimGranted || !repeat.Transition.Repeated || repeat.Recorded {
		e.t.Fatalf("repeated claim = %+v, %v; want granted, repeated, not recorded", repeat, err)
	}
	if !reflect.DeepEqual(repeat.Transition.Attempt(), first.Transition.Attempt()) {
		e.t.Errorf("repeated claim attempt = %+v, want the first %+v", repeat.Transition.Attempt(), first.Transition.Attempt())
	}
	e.unchanged("repeated claim", stored)

	other, err := e.s.ClaimTask(e.ctx, e.claimInput(j.ID, 0))
	if err != nil || other.Outcome != core.ClaimLeased {
		e.t.Errorf("claim with another request id = %q, %v; want leased", other.Outcome, err)
	}

	e.retry(j.ID, 0, 1, time.Second)
	e.clk.Advance(time.Second)
	ended := in
	ended.Sequence = e.seq(j.ID, 0)
	ended.Now = e.now()
	res, err := e.s.ClaimTask(e.ctx, ended)
	if err != nil || res.Outcome != core.ClaimStale {
		e.t.Errorf("claim with the request id of an ended attempt = %q, %v; want stale", res.Outcome, err)
	}
}

func testClaimPreviousHeartbeat(e *env) {
	j := e.create(e.spec(1))
	if res := e.claim(j.ID, 0); res.PreviousHeartbeat != nil {
		e.t.Errorf("first claim carries previous heartbeat %+v, want none", res.PreviousHeartbeat)
	}
	e.clk.Advance(time.Second)
	beatAt := e.now()
	payload := json.RawMessage(`{"progress":40}`)
	if _, err := e.s.HeartbeatTask(e.ctx, core.HeartbeatTaskInput{
		JobID: j.ID, Attempt: 1, Sequence: e.seq(j.ID, 0), Payload: payload, Now: beatAt,
	}); err != nil {
		e.t.Fatalf("HeartbeatTask: %v", err)
	}
	e.retry(j.ID, 0, 1, time.Second)
	e.clk.Advance(time.Second)

	res := e.claim(j.ID, 0)
	if hb := res.PreviousHeartbeat; hb == nil || !hb.At.Equal(beatAt) || !jsonEqual(hb.Payload, payload) {
		e.t.Errorf("previous heartbeat = %+v, want %s at %s", hb, payload, beatAt)
	}
	if res.Transition.Attempt().Number != 2 {
		e.t.Errorf("granted attempt %d, want 2", res.Transition.Attempt().Number)
	}
}

func testClaimOutcomes(e *env) {
	outcome := func(what string, in core.ClaimTaskInput, want core.ClaimOutcome) {
		e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
		before := e.get(in.JobID)
		res, err := e.s.ClaimTask(e.ctx, in)
		if err != nil || res.Outcome != want {
			e.t.Errorf("%s: ClaimTask = %q, %v; want %q", what, res.Outcome, err, want)
			return
		}
		if res.Recorded || res.Spec.ID != before.SpecID || res.Transition.TaskIndex != in.Index {
			e.t.Errorf("%s: result = %+v, want the job as read, unrecorded, with its spec", what, res)
		}
		e.unchanged(what, before)
	}

	j := e.create(e.spec(2))
	refused := e.claimInput(j.ID, 0)
	refused.Namespace = "ns-other"
	outcome("another namespace", refused, core.ClaimRefused)
	stale := e.claimInput(j.ID, 0)
	stale.Sequence = e.next()
	outcome("another sequence", stale, core.ClaimStale)
	outcome("a waiting task", e.claimInput(j.ID, 1), core.ClaimStale)

	e.claim(j.ID, 0)
	outcome("a leased task", e.claimInput(j.ID, 0), core.ClaimLeased)
	e.clk.Advance(timeout + time.Second)
	outcome("a lapsed lease", e.claimInput(j.ID, 0), core.ClaimLapsed)

	later := e.create(e.spec(1))
	e.claim(later.ID, 0)
	e.retry(later.ID, 0, 1, time.Minute)
	outcome("a task due later", e.claimInput(later.ID, 0), core.ClaimNotDue)

	done := e.create(e.spec(1))
	e.claim(done.ID, 0)
	e.complete(done.ID, 0, 1, nil)
	outcome("a succeeded task", e.claimInput(done.ID, 0), core.ClaimFinished)

	missing := e.claimInput(done.ID, 0)
	missing.Index = 1
	_, err := e.s.ClaimTask(e.ctx, missing)
	e.wantErr("ClaimTask of a missing task", err, core.ErrNotFound)
	missing.JobID, missing.Index = e.newID("missing"), 0
	_, err = e.s.ClaimTask(e.ctx, missing)
	e.wantErr("ClaimTask of a missing job", err, core.ErrNotFound)
}

func testStaleAttempt(e *env) {
	// writes runs every fenced write against the Task at index 0 of the Job with attempt and
	// sequence, and expects each to be refused as stale and to leave the Job unchanged.
	writes := func(what, jobID string, attempt int, seq int64) {
		e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
		now := e.now()
		before := e.get(jobID)
		_, err := e.s.HeartbeatTask(e.ctx, core.HeartbeatTaskInput{JobID: jobID, Attempt: attempt, Sequence: seq, Now: now})
		e.wantErr(what+": HeartbeatTask", err, core.ErrStaleAttempt)
		_, err = e.s.CompleteTask(e.ctx, core.CompleteTaskInput{JobID: jobID, Attempt: attempt, Sequence: seq, Now: now})
		e.wantErr(what+": CompleteTask", err, core.ErrStaleAttempt)
		_, err = e.s.RetryTask(e.ctx, core.RetryTaskInput{JobID: jobID, Attempt: attempt, Sequence: seq, WakeSeq: e.next(), Now: now})
		e.wantErr(what+": RetryTask", err, core.ErrStaleAttempt)
		_, err = e.s.FailTask(e.ctx, core.FailTaskInput{JobID: jobID, Attempt: attempt, Sequence: seq, Now: now})
		e.wantErr(what+": FailTask", err, core.ErrStaleAttempt)
		_, err = e.s.TimeOutTask(e.ctx, core.TimeOutTaskInput{JobID: jobID, Attempt: attempt, Sequence: seq, WakeSeq: e.next(), Now: now.Add(timeout + time.Second)})
		e.wantErr(what+": TimeOutTask", err, core.ErrStaleAttempt)
		e.unchanged(what, before)
	}

	j := e.create(e.spec(1))
	e.claim(j.ID, 0)
	seq := e.seq(j.ID, 0)
	writes("another attempt", j.ID, 2, seq)
	writes("another sequence", j.ID, 1, seq+1000)

	e.retry(j.ID, 0, 1, time.Second)
	writes("an ended attempt", j.ID, 1, e.seq(j.ID, 0))
}

func testHeartbeat(e *env) {
	j := e.create(e.spec(1))
	start := e.now()
	e.claim(j.ID, 0)
	seq := e.seq(j.ID, 0)
	beat := func(payload json.RawMessage) core.Transition {
		e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
		tr, err := e.s.HeartbeatTask(e.ctx, core.HeartbeatTaskInput{JobID: j.ID, Attempt: 1, Sequence: seq, Payload: payload, Now: e.now()})
		if err != nil {
			e.t.Fatalf("HeartbeatTask: %v", err)
		}
		return tr
	}

	e.clk.Advance(30 * time.Second)
	tr := beat(json.RawMessage(`{"p":1}`))
	if a := tr.Attempt(); !a.LeaseUntil.Equal(e.now().Add(timeout)) || a.Heartbeat == nil || !jsonEqual(a.Heartbeat.Payload, json.RawMessage(`{"p":1}`)) {
		e.t.Errorf("attempt after a heartbeat = %+v, want the lease extended and the payload", a)
	}

	// Past the first Lease, which the heartbeat extended.
	e.clk.Advance(50 * time.Second)
	if e.now().Before(start.Add(timeout)) {
		e.t.Fatal("the clock has not passed the first lease")
	}
	beat(json.RawMessage(`{"p":2}`))
	a := e.get(j.ID).Tasks[0].Attempts[0]
	if a.Heartbeat == nil || !a.Heartbeat.At.Equal(e.now()) || !jsonEqual(a.Heartbeat.Payload, json.RawMessage(`{"p":2}`)) {
		e.t.Errorf("stored heartbeat = %+v, want the replaced payload at now", a.Heartbeat)
	}

	beat(nil)
	got := e.get(j.ID).Tasks[0]
	if got.Attempts[0].Heartbeat != nil {
		e.t.Errorf("heartbeat = %+v after an empty one, want none", got.Attempts[0].Heartbeat)
	}
	if got.WakeSeq != seq {
		e.t.Errorf("WakeSeq = %d after heartbeats, want %d", got.WakeSeq, seq)
	}
}

func testComplete(e *env) {
	j := e.create(e.spec(2))
	e.claim(j.ID, 0)
	wake := e.get(j.ID).Tasks[0]
	e.clk.Advance(time.Second)
	tr := e.complete(j.ID, 0, 1, json.RawMessage(`{"ok":true}`))

	got := e.get(j.ID)
	if !reflect.DeepEqual(got, tr.Job) {
		e.t.Errorf("stored job differs from the transition's:\n got %+v\nwant %+v", got, tr.Job)
	}
	t0, t1 := got.Tasks[0], got.Tasks[1]
	if a := t0.Attempts[0]; t0.State != core.TaskSucceeded || a.Outcome != core.OutcomeSucceeded || !a.Ended.Equal(e.now()) {
		e.t.Errorf("completed task = %+v, want succeeded with its attempt", t0)
	}
	if t0.WakeSeq != wake.WakeSeq || t0.WakeHandle != wake.WakeHandle {
		e.t.Errorf("completed task wake-up = %d %q, want its own %d %q", t0.WakeSeq, t0.WakeHandle, wake.WakeSeq, wake.WakeHandle)
	}
	if t1.State != core.TaskPending || !t1.Due.Equal(e.now()) || t1.WakeHandle != "next" || t1.WakeSeq != e.n {
		e.t.Errorf("next task = %+v, want pending, due now, with the next Wake-up", t1)
	}
	if got.State != core.JobRunning {
		e.t.Errorf("job is %s, want running", got.State)
	}

	e.claim(j.ID, 1)
	e.complete(j.ID, 1, 1, nil)
	if got := e.get(j.ID); got.State != core.JobSucceeded || !got.CompletedAt.Equal(e.now()) {
		e.t.Errorf("job = %s completed at %s, want succeeded now", got.State, got.CompletedAt)
	}
}

func testRetry(e *env) {
	j := e.create(e.spec(1))
	e.claim(j.ID, 0)
	tr := e.retry(j.ID, 0, 1, 0)
	got := e.get(j.ID).Tasks[0]
	if a := got.Attempts[0]; a.Outcome != core.OutcomeRetried || a.Error != "boom" {
		e.t.Errorf("retried attempt = %+v, want retried with its error", a)
	}
	if got.State != core.TaskPending || !got.Due.Equal(e.now().Add(backoff)) || got.WakeSeq != e.n || got.WakeHandle != "retry" {
		e.t.Errorf("retried task = %+v, want pending, due after the backoff, with the new Wake-up", got)
	}
	if !reflect.DeepEqual(e.get(j.ID), tr.Job) {
		e.t.Error("stored job differs from the transition's")
	}

	e.clk.Advance(backoff)
	e.claim(j.ID, 0)
	wake := e.get(j.ID).Tasks[0]
	e.retry(j.ID, 0, 2, 5*time.Second)
	got = e.get(j.ID).Tasks[0]
	if got.State != core.TaskFailed || got.Attempts[1].Outcome != core.OutcomeFailed {
		e.t.Errorf("task after its last retry = %+v, want failed", got)
	}
	if got.WakeSeq != wake.WakeSeq || got.WakeHandle != wake.WakeHandle {
		e.t.Errorf("failed task wake-up = %d %q, want unchanged %d %q", got.WakeSeq, got.WakeHandle, wake.WakeSeq, wake.WakeHandle)
	}
	if s := e.get(j.ID).State; s != core.JobFailed {
		e.t.Errorf("job is %s, want failed", s)
	}

	asked := e.create(e.spec(1))
	e.claim(asked.ID, 0)
	e.retry(asked.ID, 0, 1, 5*time.Second)
	if due := e.get(asked.ID).Tasks[0].Due; !due.Equal(e.now().Add(5 * time.Second)) {
		e.t.Errorf("due = %s, want the asked delay after now", due)
	}
}

func testFail(e *env) {
	j := e.create(e.spec(2))
	e.claim(j.ID, 0)
	if _, err := e.s.FailTask(e.ctx, core.FailTaskInput{JobID: j.ID, Attempt: 1, Sequence: e.seq(j.ID, 0), Error: "fatal", Now: e.now()}); err != nil {
		e.t.Fatalf("FailTask: %v", err)
	}
	got := e.get(j.ID)
	if a := got.Tasks[0].Attempts[0]; a.Outcome != core.OutcomeFailed || a.Error != "fatal" {
		e.t.Errorf("failed attempt = %+v, want failed with its error", a)
	}
	if got.Tasks[0].State != core.TaskFailed || got.State != core.JobFailed || got.Tasks[1].State != core.TaskWaiting {
		e.t.Errorf("job = %+v, want the task and the job failed, the next task waiting", got)
	}
}

func testResult(e *env) {
	j := e.create(e.spec(2))
	_, err := e.s.GetTaskResult(e.ctx, j.ID, 0)
	e.wantErr("GetTaskResult of a pending task", err, core.ErrNotSucceeded)
	_, err = e.s.GetTaskResult(e.ctx, j.ID, 2)
	e.wantErr("GetTaskResult of a missing task", err, core.ErrNotFound)
	_, err = e.s.GetTaskResult(e.ctx, e.newID("missing"), 0)
	e.wantErr("GetTaskResult of a missing job", err, core.ErrNotFound)

	e.claim(j.ID, 0)
	seq := e.seq(j.ID, 0)
	result := json.RawMessage(`{"total": 12, "items": ["a", "b"]}`)
	e.complete(j.ID, 0, 1, result)
	got, err := e.s.GetTaskResult(e.ctx, j.ID, 0)
	if err != nil || !jsonEqual(got, result) {
		e.t.Errorf("GetTaskResult = %s, %v; want %s", got, err, result)
	}

	_, err = e.s.CompleteTask(e.ctx, core.CompleteTaskInput{JobID: j.ID, Attempt: 1, Sequence: seq, Result: json.RawMessage(`{"second":true}`), Now: e.now()})
	e.wantErr("a second success report", err, core.ErrStaleAttempt)
	if got, err := e.s.GetTaskResult(e.ctx, j.ID, 0); err != nil || !jsonEqual(got, result) {
		e.t.Errorf("GetTaskResult after a second report = %s, %v; want the first %s", got, err, result)
	}

	e.claim(j.ID, 1)
	e.complete(j.ID, 1, 1, nil)
	_, err = e.s.GetTaskResult(e.ctx, j.ID, 1)
	e.wantErr("GetTaskResult of a success without a result", err, core.ErrNoResult)
}

func testNextTaskDueAfterSuccess(e *env) {
	j := e.create(e.spec(2))
	if res, err := e.s.ClaimTask(e.ctx, e.claimInput(j.ID, 1)); err != nil || res.Outcome != core.ClaimStale {
		e.t.Errorf("claim of the second task before the first succeeds = %q, %v; want stale", res.Outcome, err)
	}
	e.claim(j.ID, 0)
	e.retry(j.ID, 0, 1, time.Second)
	e.clk.Advance(time.Second)
	if res, err := e.s.ClaimTask(e.ctx, e.claimInput(j.ID, 1)); err != nil || res.Outcome != core.ClaimStale {
		e.t.Errorf("claim of the second task after a retry of the first = %q, %v; want stale", res.Outcome, err)
	}
	e.claim(j.ID, 0)
	e.complete(j.ID, 0, 2, nil)
	if res := e.claim(j.ID, 1); res.Transition.Attempt().Number != 1 {
		e.t.Errorf("second task attempt %d, want 1", res.Transition.Attempt().Number)
	}
}

func testTimeOut(e *env) {
	j := e.create(e.spec(1))
	e.claim(j.ID, 0)
	leaseWake := e.get(j.ID).Tasks[0].WakeAt
	timeOut := func(attempt int) (core.Transition, error) {
		return e.s.TimeOutTask(e.ctx, core.TimeOutTaskInput{
			JobID: j.ID, Attempt: attempt, Sequence: e.seq(j.ID, 0),
			WakeSeq: e.next(), WakeHandle: "timeout", WakeAt: e.now().Add(backoff), Now: e.now(),
		})
	}

	e.clk.Advance(timeout - time.Second)
	before := e.get(j.ID)
	_, err := timeOut(1)
	e.wantErr("TimeOutTask under a live lease", err, core.ErrLeased)
	e.unchanged("TimeOutTask under a live lease", before)

	// The Lease lapses at its LeaseUntil, the instant the claim's lease Wake-up is due, so the
	// Wake-up delivered on time settles the Attempt.
	e.clk.Advance(time.Second)
	if !e.now().Equal(leaseWake) {
		e.t.Fatalf("now = %s, want the claim's lease Wake-up at %s", e.now(), leaseWake)
	}
	if _, err := timeOut(1); err != nil {
		e.t.Fatalf("TimeOutTask at the lease Wake-up: %v", err)
	}
	got := e.get(j.ID)
	task := got.Tasks[0]
	if a := task.Attempts[0]; a.Outcome != core.OutcomeTimedOut || !a.Ended.Equal(e.now()) {
		e.t.Errorf("timed out attempt = %+v, want timed out now", a)
	}
	if task.State != core.TaskPending || !task.Due.Equal(e.now().Add(backoff)) || task.WakeHandle != "timeout" || task.WakeSeq != e.n {
		e.t.Errorf("timed out task = %+v, want pending after the backoff with the new Wake-up", task)
	}

	e.clk.Advance(backoff)
	e.claim(j.ID, 0)
	e.clk.Advance(timeout + time.Second)
	if _, err := timeOut(2); err != nil {
		e.t.Fatalf("TimeOutTask of the last attempt: %v", err)
	}
	got = e.get(j.ID)
	if got.Tasks[0].State != core.TaskFailed || got.State != core.JobFailed || len(got.Tasks[0].Attempts) != maxAttempts {
		e.t.Errorf("job after the last attempt timed out = %+v, want the task and the job failed", got)
	}
}

func testReplaceTaskWakeup(e *env) {
	j := e.create(e.spec(1))
	before := e.get(j.ID)
	seq := before.Tasks[0].WakeSeq
	at := e.now().Add(time.Hour)

	err := e.s.ReplaceTaskWakeup(e.ctx, core.ReplaceTaskWakeupInput{JobID: j.ID, ExpectedSeq: seq + 1000, NewSeq: e.next(), Handle: "new", WakeAt: at})
	e.wantErr("ReplaceTaskWakeup on another sequence", err, core.ErrStaleAttempt)
	e.unchanged("ReplaceTaskWakeup on another sequence", before)

	newSeq := e.next()
	if err := e.s.ReplaceTaskWakeup(e.ctx, core.ReplaceTaskWakeupInput{JobID: j.ID, ExpectedSeq: seq, NewSeq: newSeq, Handle: "new", WakeAt: at}); err != nil {
		e.t.Fatalf("ReplaceTaskWakeup: %v", err)
	}
	want := before
	want.Tasks = append([]core.Task(nil), before.Tasks...)
	want.Tasks[0].WakeSeq, want.Tasks[0].WakeHandle = newSeq, "new"
	got := e.get(j.ID)
	if !got.Tasks[0].WakeAt.Equal(at) {
		e.t.Errorf("WakeAt = %s, want %s", got.Tasks[0].WakeAt, at)
	}
	got.Tasks[0].WakeAt = want.Tasks[0].WakeAt
	if !reflect.DeepEqual(got, want) {
		e.t.Errorf("job after ReplaceTaskWakeup:\n got %+v\nwant %+v", got, want)
	}

	err = e.s.ReplaceTaskWakeup(e.ctx, core.ReplaceTaskWakeupInput{JobID: j.ID, Index: 1, ExpectedSeq: newSeq})
	e.wantErr("ReplaceTaskWakeup of a missing task", err, core.ErrNotFound)
	err = e.s.ReplaceTaskWakeup(e.ctx, core.ReplaceTaskWakeupInput{JobID: e.newID("missing")})
	e.wantErr("ReplaceTaskWakeup of a missing job", err, core.ErrNotFound)
}

func testListOverdueTasks(e *env) {
	start := e.now()
	// wakeAt creates a Job whose first Task's Wake-up is due d after start.
	wakeAt := func(d time.Duration) core.Job {
		j := e.create(e.spec(1))
		if err := e.s.ReplaceTaskWakeup(e.ctx, core.ReplaceTaskWakeupInput{
			JobID: j.ID, ExpectedSeq: j.Tasks[0].WakeSeq, NewSeq: e.next(), Handle: core.Handle("h-" + j.ID), WakeAt: start.Add(d),
		}); err != nil {
			e.t.Fatalf("ReplaceTaskWakeup: %v", err)
		}
		return e.get(j.ID)
	}
	// A succeeded Task keeps the Wake-up of its claim, due at start plus the Lease, and is never
	// overdue.
	done := e.create(e.spec(1))
	e.claim(done.ID, 0)
	e.complete(done.ID, 0, 1, nil)
	third := wakeAt(3 * time.Minute)
	first := wakeAt(time.Minute)
	second := wakeAt(2 * time.Minute)
	// fresh has its first Task's Wake-up at start and a waiting second Task with no Wake-up.
	fresh := e.create(e.spec(2))

	list := func(before time.Time, limit int) []string {
		e.t.Helper() // [lydite:exclude_from_mutation][t.Helper only moves the line a failure is reported at]
		got, err := e.s.ListOverdueTasks(e.ctx, before, limit)
		if err != nil {
			e.t.Fatalf("ListOverdueTasks: %v", err)
		}
		var ids []string
		for _, o := range got {
			ids = append(ids, o.JobID)
		}
		return ids
	}
	threshold := start.Add(150 * time.Second)
	if got, want := list(threshold, 10), []string{fresh.ID, first.ID, second.ID}; !reflect.DeepEqual(got, want) {
		e.t.Errorf("overdue = %v, want %v, oldest first", got, want)
	}
	if got, want := list(threshold, 2), []string{fresh.ID, first.ID}; !reflect.DeepEqual(got, want) {
		e.t.Errorf("overdue with limit 2 = %v, want %v", got, want)
	}
	if got := list(start.Add(time.Minute), 10); !reflect.DeepEqual(got, []string{fresh.ID}) {
		e.t.Errorf("overdue before the first WakeAt = %v, want only %s, whose WakeAt is earlier", got, fresh.ID)
	}
	if got, want := list(start.Add(time.Hour), 10), []string{fresh.ID, first.ID, second.ID, third.ID}; !reflect.DeepEqual(got, want) {
		e.t.Errorf("overdue past every WakeAt = %v, want %v", got, want)
	}

	got, err := e.s.ListOverdueTasks(e.ctx, threshold, 10)
	if err != nil || len(got) != 3 {
		e.t.Fatalf("ListOverdueTasks = %+v, %v", got, err)
	}
	ft := first.Tasks[0]
	if o := got[1]; o.Index != 0 || o.WakeSeq != ft.WakeSeq || string(o.WakeHandle) != ft.WakeHandle || !o.WakeAt.Equal(ft.WakeAt) || o.Namespace != namespace || o.Kind != kind {
		e.t.Errorf("overdue task = %+v, want the Wake-up of %+v with its namespace and kind", o, ft)
	}

	if err := e.s.ReplaceTaskWakeup(e.ctx, core.ReplaceTaskWakeupInput{
		JobID: first.ID, ExpectedSeq: ft.WakeSeq, NewSeq: e.next(), Handle: "later", WakeAt: start.Add(time.Hour),
	}); err != nil {
		e.t.Fatalf("ReplaceTaskWakeup: %v", err)
	}
	if got, want := list(threshold, 10), []string{fresh.ID, second.ID}; !reflect.DeepEqual(got, want) {
		e.t.Errorf("overdue after re-registering %s = %v, want %v", first.ID, got, want)
	}
}

func testRollback(e *env) {
	j := e.create(e.spec(2))
	e.claim(j.ID, 0)
	before := e.get(j.ID)
	seq := before.Tasks[0].WakeSeq

	_, err := e.s.CompleteTask(e.ctx, core.CompleteTaskInput{
		JobID: j.ID, Attempt: 1, Sequence: seq, Result: oversized(core.DefaultMaxResultBytes),
		WakeSeq: e.next(), WakeHandle: "next", WakeAt: e.now(), Now: e.now(),
	})
	e.wantErr("CompleteTask with an oversized result", err, core.ErrResultTooLarge)
	e.unchanged("CompleteTask with an oversized result", before)

	_, err = e.s.HeartbeatTask(e.ctx, core.HeartbeatTaskInput{
		JobID: j.ID, Attempt: 1, Sequence: seq, Payload: oversized(core.DefaultMaxHeartbeatBytes), Now: e.now(),
	})
	e.wantErr("HeartbeatTask with an oversized payload", err, core.ErrResultTooLarge)
	e.unchanged("HeartbeatTask with an oversized payload", before)
}

// oversized returns a JSON string one byte longer than limit.
func oversized(limit int) json.RawMessage {
	return json.RawMessage(`"` + strings.Repeat("x", limit-1) + `"`)
}

func testNamespace(e *env) {
	name := e.newID("ns")
	_, err := e.s.GetNamespace(e.ctx, name)
	e.wantErr("GetNamespace of a missing namespace", err, core.ErrNotFound)

	for _, addr := range []string{"https://a.example", "https://b.example"} {
		if err := e.s.SaveNamespace(e.ctx, core.Namespace{Name: name, Address: addr}); err != nil {
			e.t.Fatalf("SaveNamespace: %v", err)
		}
		if got, err := e.s.GetNamespace(e.ctx, name); err != nil || got != (core.Namespace{Name: name, Address: addr}) {
			e.t.Errorf("GetNamespace = %+v, %v; want address %q", got, err, addr)
		}
	}
}
