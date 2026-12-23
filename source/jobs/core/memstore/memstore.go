// Package memstore is a core.Store held in memory, for tests and for a single process that needs no
// durability. Every write runs under one mutex, so it is atomic and isolated, and nothing survives
// the process.
package memstore

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.vipengele.org/jobs/core"
)

// defaultLimit is the page size of ListJobs when the filter sets none.
const defaultLimit = 100

var _ core.Store = (*Store)(nil)

// Store is a core.Store in memory. It copies every value it takes and every value it returns, so
// a caller never aliases what it holds. A write that fails changes nothing: it loads a copy,
// calls the transition on it and saves only when every step succeeded. The zero value is not
// usable; call New.
type Store struct {
	mu         sync.Mutex
	jobs       map[string]core.Job
	specs      map[string]core.JobSpec
	keys       map[string]string // idempotency key -> the id of the Job that holds it
	namespaces map[string]core.Namespace
	generated  int
}

// New returns an empty Store.
func New() *Store {
	s := &Store{}
	s.reset()
	return s
}

// Reset empties the Store.
func (s *Store) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset()
}

func (s *Store) reset() {
	s.jobs = map[string]core.Job{}
	s.specs = map[string]core.JobSpec{}
	s.keys = map[string]string{}
	s.namespaces = map[string]core.Namespace{}
	s.generated = 0
}

// GetJob implements core.Store.
func (s *Store) GetJob(_ context.Context, id string) (core.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return core.Job{}, fmt.Errorf("%w: job %q", core.ErrNotFound, id)
	}
	return cloneJob(j), nil
}

// GetJobSpec implements core.Store.
func (s *Store) GetJobSpec(_ context.Context, id string) (core.JobSpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, ok := s.specs[id]
	if !ok {
		return core.JobSpec{}, fmt.Errorf("%w: job spec %q", core.ErrNotFound, id)
	}
	return cloneSpec(spec), nil
}

// ListJobs implements core.Store. The cursor is the Created time and the id of the last Job of
// the previous page, so a page reads on from where that one ended whatever was created since.
func (s *Store) ListJobs(_ context.Context, f core.JobFilter) (core.JobPage, error) {
	var after *core.Job
	if f.Cursor != "" {
		c, err := parseCursor(f.Cursor)
		if err != nil {
			return core.JobPage{}, err
		}
		after = &c
	}
	limit := f.Limit
	if limit <= 0 {
		limit = defaultLimit
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []core.Job
	for _, j := range s.jobs {
		if s.matches(j, f) && (after == nil || newerFirst(*after, j) < 0) {
			matched = append(matched, j)
		}
	}
	slices.SortFunc(matched, newerFirst)

	var page core.JobPage
	for i, j := range matched {
		if i == limit {
			last := page.Jobs[len(page.Jobs)-1]
			page.NextCursor = strconv.FormatInt(last.Created.UnixNano(), 10) + ":" + last.ID
			break
		}
		page.Jobs = append(page.Jobs, cloneJob(j))
	}
	return page, nil
}

// newerFirst orders Jobs newest Created first, and by descending id within one Created time.
func newerFirst(a, b core.Job) int {
	if c := b.Created.Compare(a.Created); c != 0 {
		return c
	}
	return cmp.Compare(b.ID, a.ID)
}

func parseCursor(cursor string) (core.Job, error) {
	nanos, id, ok := strings.Cut(cursor, ":")
	n, err := strconv.ParseInt(nanos, 10, 64)
	if !ok || err != nil {
		return core.Job{}, fmt.Errorf("%w: cursor %q", core.ErrInvalid, cursor)
	}
	return core.Job{ID: id, Created: time.Unix(0, n)}, nil
}

// matches reports whether j matches every set field of f.
func (s *Store) matches(j core.Job, f core.JobFilter) bool {
	spec := s.specs[j.SpecID]
	switch {
	case f.State != "" && j.State != f.State,
		f.Name != "" && spec.Name != f.Name,
		!f.From.IsZero() && j.Created.Before(f.From),
		!f.To.IsZero() && !j.Created.Before(f.To):
		return false
	}
	for _, tag := range f.Tags {
		if !slices.Contains(spec.Tags, tag) {
			return false
		}
	}
	return f.Namespace == "" || slices.ContainsFunc(spec.Tasks, func(t core.TaskSpec) bool {
		return t.Namespace == f.Namespace
	})
}

// GetTaskResult implements core.Store.
func (s *Store) GetTaskResult(_ context.Context, job string, index int) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, _, err := s.load(job, index)
	if err != nil {
		return nil, err
	}
	t := j.Tasks[index]
	switch {
	case t.State != core.TaskSucceeded:
		return nil, fmt.Errorf("%w: task %d of job %q is %s", core.ErrNotSucceeded, index, job, t.State)
	case len(t.Result) == 0:
		return nil, fmt.Errorf("%w: task %d of job %q", core.ErrNoResult, index, job)
	}
	return bytes.Clone(t.Result), nil
}

// ListOverdueTasks implements core.Store. A Task with a zero WakeAt has no Wake-up, such as a
// waiting Task, and is never overdue.
func (s *Store) ListOverdueTasks(_ context.Context, before time.Time, limit int) ([]core.OverdueTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var overdue []core.OverdueTask
	for _, j := range s.jobs {
		spec := s.specs[j.SpecID]
		for _, t := range j.Tasks {
			if t.State == core.TaskSucceeded || t.State == core.TaskFailed || t.WakeAt.IsZero() || !t.WakeAt.Before(before) {
				continue
			}
			overdue = append(overdue, core.OverdueTask{
				JobID:      j.ID,
				Index:      t.Index,
				WakeSeq:    t.WakeSeq,
				WakeHandle: core.Handle(t.WakeHandle),
				WakeAt:     t.WakeAt,
				Namespace:  spec.Tasks[t.Index].Namespace,
				Kind:       spec.Tasks[t.Index].Kind,
			})
		}
	}
	slices.SortFunc(overdue, func(a, b core.OverdueTask) int {
		return cmp.Or(a.WakeAt.Compare(b.WakeAt), cmp.Compare(a.JobID, b.JobID), cmp.Compare(a.Index, b.Index))
	})
	return overdue[:min(len(overdue), max(limit, 0))], nil
}

// GetNamespace implements core.Store.
func (s *Store) GetNamespace(_ context.Context, name string) (core.Namespace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ns, ok := s.namespaces[name]
	if !ok {
		return core.Namespace{}, fmt.Errorf("%w: namespace %q", core.ErrNotFound, name)
	}
	return ns, nil
}

// SaveNamespace implements core.Store.
func (s *Store) SaveNamespace(_ context.Context, ns core.Namespace) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.namespaces[ns.Name] = ns
	return nil
}

// CreateJob implements core.Store. A Spec without a Key is given a key no other Job holds, and one
// without an ID is given one derived from JobID.
func (s *Store) CreateJob(_ context.Context, in core.CreateJobInput) (core.Job, error) {
	if err := in.Validate(); err != nil {
		return core.Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.jobs[in.JobID]; ok || in.JobID == "" {
		return core.Job{}, fmt.Errorf("%w: job id %q is empty or taken", core.ErrConflict, in.JobID)
	}
	spec := cloneSpec(in.Spec)
	if spec.ID == "" {
		spec.ID = "spec-" + in.JobID
	}
	for generate := spec.Key == ""; generate; _, generate = s.keys[spec.Key] {
		s.generated++
		spec.Key = "memstore-" + strconv.Itoa(s.generated) + "-" + in.JobID
	}
	if first, ok := s.keys[spec.Key]; ok {
		return core.Job{}, &core.DuplicateKeyError{Key: spec.Key, JobID: first}
	}
	if _, ok := s.specs[spec.ID]; ok {
		return core.Job{}, fmt.Errorf("%w: spec id %q is taken", core.ErrConflict, spec.ID)
	}

	j := core.Job{
		ID:            in.JobID,
		SpecID:        spec.ID,
		CorrelationID: in.CorrelationID,
		Created:       in.Now,
		State:         core.JobPending,
		Tasks:         core.NewTasks(spec, in.Due),
	}
	setWakeup(&j.Tasks[0], in.WakeSeq, in.WakeHandle, in.WakeAt)
	s.specs[spec.ID] = spec
	s.keys[spec.Key] = j.ID
	s.jobs[j.ID] = j
	return cloneJob(j), nil
}

// ClaimTask implements core.Store. The fences apply in order: the Namespace, a finished Task, a
// repeat of the open Attempt's claim, the sequence number, then the transition's own.
func (s *Store) ClaimTask(_ context.Context, in core.ClaimTaskInput) (core.ClaimResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, spec, err := s.load(in.JobID, in.Index)
	if err != nil {
		return core.ClaimResult{}, err
	}
	res := core.ClaimResult{
		Transition: core.Transition{Job: cloneJob(j), TaskIndex: in.Index},
		Spec:       cloneSpec(spec),
	}
	t := j.Tasks[in.Index]
	ts := spec.Tasks[in.Index]
	switch {
	case in.Namespace != ts.Namespace:
		res.Outcome = core.ClaimRefused
		return res, nil
	case t.State == core.TaskSucceeded || t.State == core.TaskFailed:
		res.Outcome = core.ClaimFinished
		return res, nil
	case !repeats(t, in) && in.Sequence != t.WakeSeq:
		res.Outcome = core.ClaimStale
		return res, nil
	}

	tr, err := j.ClaimTask(in.Index, ts, in.ClaimRequestID, in.Now)
	switch {
	case err == nil:
	case errors.Is(err, core.ErrLeased):
		res.Outcome = core.ClaimLeased
		return res, nil
	case errors.Is(err, core.ErrNotDue):
		res.Outcome = core.ClaimNotDue
		return res, nil
	case errors.Is(err, core.ErrStaleAttempt):
		res.Outcome = core.ClaimStale
		return res, nil
	case errors.Is(err, core.ErrConflict) && t.State == core.TaskExecuting:
		res.Outcome = core.ClaimLapsed
		return res, nil
	case errors.Is(err, core.ErrConflict) && t.State == core.TaskWaiting:
		res.Outcome = core.ClaimStale
		return res, nil
	default:
		return core.ClaimResult{}, err
	}

	res.Outcome = core.ClaimGranted
	if !tr.Repeated {
		setWakeup(&tr.Job.Tasks[in.Index], in.WakeSeq, in.WakeHandle, in.WakeAt)
		s.jobs[j.ID] = cloneJob(tr.Job)
		res.Recorded = true
	}
	res.Transition = tr
	if a := tr.Task().Attempts; len(a) > 1 {
		res.PreviousHeartbeat = cloneHeartbeat(a[len(a)-2].Heartbeat)
	}
	return res, nil
}

// repeats reports whether in repeats the claim of t's open Attempt under a live Lease.
func repeats(t core.Task, in core.ClaimTaskInput) bool {
	if in.ClaimRequestID == "" || t.State != core.TaskExecuting || len(t.Attempts) == 0 {
		return false
	}
	return t.Attempts[len(t.Attempts)-1].ClaimRequestID == in.ClaimRequestID && t.Effective(in.Now) == core.TaskExecuting
}

// HeartbeatTask implements core.Store.
func (s *Store) HeartbeatTask(_ context.Context, in core.HeartbeatTaskInput) (core.Transition, error) {
	return s.write(in.JobID, in.Index, in.Sequence, func(j core.Job, ts core.TaskSpec) (core.Transition, error) {
		return j.HeartbeatTask(in.Index, ts, in.Attempt, in.Payload, in.Now)
	})
}

// CompleteTask implements core.Store.
func (s *Store) CompleteTask(_ context.Context, in core.CompleteTaskInput) (core.Transition, error) {
	return s.write(in.JobID, in.Index, in.Sequence, func(j core.Job, _ core.TaskSpec) (core.Transition, error) {
		tr, err := j.CompleteTask(in.Index, in.Attempt, in.Result, in.Now)
		if err == nil && in.Index+1 < len(tr.Job.Tasks) {
			setWakeup(&tr.Job.Tasks[in.Index+1], in.WakeSeq, in.WakeHandle, in.WakeAt)
		}
		return tr, err
	})
}

// RetryTask implements core.Store.
func (s *Store) RetryTask(_ context.Context, in core.RetryTaskInput) (core.Transition, error) {
	return s.write(in.JobID, in.Index, in.Sequence, func(j core.Job, ts core.TaskSpec) (core.Transition, error) {
		tr, err := j.RetryTask(in.Index, ts, in.Attempt, in.RetryAfter, in.Error, in.Now)
		if err == nil && tr.Task().State == core.TaskPending {
			setWakeup(&tr.Job.Tasks[in.Index], in.WakeSeq, in.WakeHandle, in.WakeAt)
		}
		return tr, err
	})
}

// FailTask implements core.Store.
func (s *Store) FailTask(_ context.Context, in core.FailTaskInput) (core.Transition, error) {
	return s.write(in.JobID, in.Index, in.Sequence, func(j core.Job, _ core.TaskSpec) (core.Transition, error) {
		return j.FailTask(in.Index, in.Attempt, in.Error, in.Now)
	})
}

// TimeOutTask implements core.Store.
func (s *Store) TimeOutTask(_ context.Context, in core.TimeOutTaskInput) (core.Transition, error) {
	return s.write(in.JobID, in.Index, in.Sequence, func(j core.Job, ts core.TaskSpec) (core.Transition, error) {
		tr, err := j.TimeOutTask(in.Index, ts, in.Attempt, in.Now)
		if err == nil && tr.Task().State == core.TaskPending {
			setWakeup(&tr.Job.Tasks[in.Index], in.WakeSeq, in.WakeHandle, in.WakeAt)
		}
		return tr, err
	})
}

// ReplaceTaskWakeup implements core.Store.
func (s *Store) ReplaceTaskWakeup(_ context.Context, in core.ReplaceTaskWakeupInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, _, err := s.load(in.JobID, in.Index)
	if err != nil {
		return err
	}
	if seq := j.Tasks[in.Index].WakeSeq; seq != in.ExpectedSeq {
		return fmt.Errorf("%w: task %d of job %q has wake-up %d, not %d", core.ErrStaleAttempt, in.Index, in.JobID, seq, in.ExpectedSeq)
	}
	j = cloneJob(j)
	setWakeup(&j.Tasks[in.Index], in.NewSeq, in.Handle, in.WakeAt)
	s.jobs[j.ID] = j
	return nil
}

// write is the fenced write of a Task: under the lock it loads the Job, fences on the Wake-up
// sequence number, calls apply and saves the Job apply returns. It saves nothing when any step
// fails.
func (s *Store) write(jobID string, index int, seq int64, apply func(core.Job, core.TaskSpec) (core.Transition, error)) (core.Transition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, spec, err := s.load(jobID, index)
	if err != nil {
		return core.Transition{}, err
	}
	if cur := j.Tasks[index].WakeSeq; cur != seq {
		return core.Transition{}, fmt.Errorf("%w: task %d of job %q has wake-up %d, not %d", core.ErrStaleAttempt, index, jobID, cur, seq)
	}
	tr, err := apply(cloneJob(j), spec.Tasks[index])
	if err != nil {
		return core.Transition{}, err
	}
	s.jobs[jobID] = cloneJob(tr.Job)
	return tr, nil
}

// load returns the Job with the id and its Job spec, or an error wrapping core.ErrNotFound when
// the Job or its Task at index does not exist. The caller holds the lock and copies before it
// writes or returns.
func (s *Store) load(jobID string, index int) (core.Job, core.JobSpec, error) {
	j, ok := s.jobs[jobID]
	if !ok {
		return core.Job{}, core.JobSpec{}, fmt.Errorf("%w: job %q", core.ErrNotFound, jobID)
	}
	if index < 0 || index >= len(j.Tasks) {
		return core.Job{}, core.JobSpec{}, fmt.Errorf("%w: task %d of job %q with %d", core.ErrNotFound, index, jobID, len(j.Tasks))
	}
	return j, s.specs[j.SpecID], nil
}

func setWakeup(t *core.Task, seq int64, h core.Handle, at time.Time) {
	t.WakeSeq = seq
	t.WakeHandle = string(h)
	t.WakeAt = at
}

func cloneJob(j core.Job) core.Job {
	j.Tasks = slices.Clone(j.Tasks)
	for i := range j.Tasks {
		t := &j.Tasks[i]
		t.Result = bytes.Clone(t.Result)
		t.Attempts = slices.Clone(t.Attempts)
		for k := range t.Attempts {
			t.Attempts[k].Heartbeat = cloneHeartbeat(t.Attempts[k].Heartbeat)
		}
	}
	return j
}

func cloneHeartbeat(hb *core.Heartbeat) *core.Heartbeat {
	if hb == nil {
		return nil
	}
	return &core.Heartbeat{At: hb.At, Payload: bytes.Clone(hb.Payload)}
}

func cloneSpec(s core.JobSpec) core.JobSpec {
	s.Tags = slices.Clone(s.Tags)
	s.Tasks = slices.Clone(s.Tasks)
	for i := range s.Tasks {
		s.Tasks[i].Payload = bytes.Clone(s.Tasks[i].Payload)
	}
	return s
}
