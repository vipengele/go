package memstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/jobs/core"
	"go.vipengele.org/jobs/core/memstore"
	"go.vipengele.org/jobs/core/storetest"
)

func TestStore(t *testing.T) {
	s := memstore.New()
	storetest.Run(t, func(*testing.T) core.Store {
		s.Reset()
		return s
	})
}

func TestStoreFromNew(t *testing.T) {
	storetest.Run(t, func(*testing.T) core.Store { return memstore.New() })
}

// TestGeneratedKeySkipsATakenKey gives other Jobs the first keys the Store could generate for
// the Job "next", so the Store has to generate past them.
func TestGeneratedKeySkipsATakenKey(t *testing.T) {
	s := memstore.New()
	spec := func(key string) core.JobSpec {
		return core.JobSpec{Key: key, Tasks: []core.TaskSpec{{Namespace: "ns", Kind: "k"}}}
	}
	taken := []string{"memstore-0-next", "memstore-1-next"}
	for i, key := range taken {
		if _, err := s.CreateJob(t.Context(), core.CreateJobInput{JobID: "taken" + taken[i], Spec: spec(key)}); err != nil {
			t.Fatalf("CreateJob with key %q: %v", key, err)
		}
	}
	created := make(chan error, 1)
	go func() {
		_, err := s.CreateJob(context.Background(), core.CreateJobInput{JobID: "next", Spec: spec("")})
		created <- err
	}()
	select {
	case err := <-created:
		if err != nil {
			t.Fatalf("CreateJob with a generated key: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("CreateJob with a generated key did not return: it keeps generating a taken key")
	}
	got, err := s.GetJobSpec(t.Context(), "spec-next")
	if err != nil || got.Key == "" || got.Key == taken[0] || got.Key == taken[1] {
		t.Errorf("generated key = %q, %v; want one no other Job holds", got.Key, err)
	}
}

// faultEnv names the fault a child process of TestStoreFaults runs the suite against.
const faultEnv = "JOBS_MEMSTORE_STORETEST_FAULT"

// TestStoreFaults runs a case of storetest against a Store with one fault, in a child process,
// and expects the case to fail with the message of the check meant to catch the fault. It
// exercises the suite's refusals, which a correct Store alone never trips. The child writes its
// coverage counters to this process's coverage directory, so the refusals count as covered.
func TestStoreFaults(t *testing.T) {
	if name := os.Getenv(faultEnv); name != "" {
		for _, f := range faults() {
			if f.name == name {
				storetest.Run(t, func(*testing.T) core.Store { return f.wrap(memstore.New()) })
				return
			}
		}
		t.Fatalf("no fault named %q", name)
	}
	for _, f := range faults() {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStoreFaults$/^"+f.suiteCase+"$", "-test.count=1")
			if dir := flag.Lookup("test.gocoverdir").Value.String(); dir != "" {
				cmd.Args = append(cmd.Args, "-test.gocoverdir="+dir)
			}
			cmd.Env = append(os.Environ(), faultEnv+"="+f.name)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("case %s passed against the fault", f.suiteCase)
			}
			if !strings.Contains(string(out), f.want) {
				t.Errorf("case %s failed without %q:\n%s", f.suiteCase, f.want, out)
			}
		})
	}
}

// fault is a Store defect, the suite case that has to catch it and the failure it reports. Each
// name is unique, since the child process finds its fault by name.
type fault struct {
	name      string
	suiteCase string
	want      string
	wrap      func(core.Store) core.Store
}

func faults() []fault {
	ctx := context.Background()
	getJobHidesNotFound := func(s core.Store) core.Store {
		return &faulty{Store: s, getJob: func(id string) (core.Job, error) {
			j, err := s.GetJob(ctx, id)
			return j, hide(err, core.ErrNotFound)
		}}
	}
	getJobSpecHidesNotFound := func(s core.Store) core.Store {
		return &faulty{Store: s, getJobSpec: func(id string) (core.JobSpec, error) {
			spec, err := s.GetJobSpec(ctx, id)
			return spec, hide(err, core.ErrNotFound)
		}}
	}
	duplicateWithoutConflict := func(s core.Store) core.Store {
		return &faulty{Store: s, createJob: func(in core.CreateJobInput) (core.Job, error) {
			j, err := s.CreateJob(ctx, in)
			if d, ok := errors.AsType[*core.DuplicateKeyError](err); ok {
				return j, asOnly{d}
			}
			return j, err
		}}
	}
	// rewriteClaim returns a Store that reports the ClaimTask outcome from as to.
	rewriteClaim := func(from, to core.ClaimOutcome) func(core.Store) core.Store {
		return func(s core.Store) core.Store {
			return &faulty{Store: s, claimTask: func(in core.ClaimTaskInput) (core.ClaimResult, error) {
				res, err := s.ClaimTask(ctx, in)
				if err == nil && res.Outcome == from {
					res.Outcome = to
				}
				return res, err
			}}
		}
	}
	// The NotFound faults hide ErrNotFound only when the Job exists, a missing Task, or only when
	// it does not, so each one trips a single check.
	jobExists := func(s core.Store, id string) bool {
		_, err := s.GetJob(ctx, id)
		return err == nil
	}
	claimHidesNotFound := func(exists bool) func(core.Store) core.Store {
		return func(s core.Store) core.Store {
			return &faulty{Store: s, claimTask: func(in core.ClaimTaskInput) (core.ClaimResult, error) {
				res, err := s.ClaimTask(ctx, in)
				if jobExists(s, in.JobID) == exists {
					err = hide(err, core.ErrNotFound)
				}
				return res, err
			}}
		}
	}
	resultHidesNotFound := func(exists bool) func(core.Store) core.Store {
		return func(s core.Store) core.Store {
			return &faulty{Store: s, getTaskResult: func(job string, index int) (json.RawMessage, error) {
				r, err := s.GetTaskResult(ctx, job, index)
				if jobExists(s, job) == exists {
					err = hide(err, core.ErrNotFound)
				}
				return r, err
			}}
		}
	}
	replaceHidesNotFound := func(exists bool) func(core.Store) core.Store {
		return func(s core.Store) core.Store {
			return &faulty{Store: s, replace: func(in core.ReplaceTaskWakeupInput) error {
				err := s.ReplaceTaskWakeup(ctx, in)
				if jobExists(s, in.JobID) == exists {
					err = hide(err, core.ErrNotFound)
				}
				return err
			}}
		}
	}

	return []fault{
		{"GetJob of a missing job hides ErrNotFound", "CreateJob", "GetJob of a missing job: error", getJobHidesNotFound},
		{"GetJob of a job refused for its key hides ErrNotFound", "CreateJobDuplicateKey", "GetJob of the refused job: error", getJobHidesNotFound},
		{"GetJob of a job refused for its key and spec id hides ErrNotFound", "CreateJobDuplicateKeyAndSpecID", "GetJob of the refused job: error", getJobHidesNotFound},
		{"GetJob of a job refused for its spec id hides ErrNotFound", "CreateJobDuplicateSpecID", "GetJob of the refused job: error", getJobHidesNotFound},
		{"GetJobSpec of a missing spec hides ErrNotFound", "CreateJob", "GetJobSpec of a missing spec: error", getJobSpecHidesNotFound},
		{"GetJobSpec of a refused spec hides ErrNotFound", "CreateJobDuplicateKey", "GetJobSpec of the refused spec: error", getJobSpecHidesNotFound},
		{"a taken key matches no ErrConflict", "CreateJobDuplicateKey", "CreateJob with a taken key: error", duplicateWithoutConflict},
		{"a taken key and spec id match no ErrConflict", "CreateJobDuplicateKeyAndSpecID", "CreateJob with a taken key and spec id: error", duplicateWithoutConflict},
		{"a refused duplicate key writes to its holder", "CreateJobDuplicateKeyAndSpecID", "CreateJob with a taken key and spec id: job changed", func(s core.Store) core.Store {
			return &faulty{Store: s, createJob: func(in core.CreateJobInput) (core.Job, error) {
				j, err := s.CreateJob(ctx, in)
				if d, ok := errors.AsType[*core.DuplicateKeyError](err); ok {
					bump(ctx, s, d.JobID, 0)
				}
				return j, err
			}}
		}},
		{"a taken spec id matches no ErrConflict", "CreateJobDuplicateSpecID", "CreateJob with a taken spec id: error", func(s core.Store) core.Store {
			return &faulty{Store: s, createJob: func(in core.CreateJobInput) (core.Job, error) {
				j, err := s.CreateJob(ctx, in)
				return j, hide(err, core.ErrConflict)
			}}
		}},
		{"a job loses its correlation id", "CorrelationID", "read: correlation id", func(s core.Store) core.Store {
			return &faulty{Store: s, getJob: func(id string) (core.Job, error) {
				j, err := s.GetJob(ctx, id)
				j.CorrelationID = ""
				return j, err
			}}
		}},
		{"an invalid correlation id is dropped", "CorrelationID", "CreateJob with an invalid correlation id: error", func(s core.Store) core.Store {
			return &faulty{Store: s, createJob: func(in core.CreateJobInput) (core.Job, error) {
				if !execctx.ValidID(in.CorrelationID) {
					in.CorrelationID = ""
				}
				return s.CreateJob(ctx, in)
			}}
		}},
		{"GetJob of a job refused for its correlation id hides ErrNotFound", "CorrelationID", "GetJob of the refused job: error", getJobHidesNotFound},
		{"CreateJob refuses a correlation id", "CorrelationID", "CreateJob with correlation id", func(s core.Store) core.Store {
			return &faulty{Store: s, createJob: func(core.CreateJobInput) (core.Job, error) {
				return core.Job{}, core.ErrInvalid
			}}
		}},
		{"a created job is returned without its correlation id", "CorrelationID", ": create: correlation id", func(s core.Store) core.Store {
			return &faulty{Store: s, createJob: func(in core.CreateJobInput) (core.Job, error) {
				j, err := s.CreateJob(ctx, in)
				j.CorrelationID = ""
				return j, err
			}}
		}},
		{"ListJobs fails", "CorrelationID", "ListJobs = ", func(s core.Store) core.Store {
			return &faulty{Store: s, listJobs: func(core.JobFilter) (core.JobPage, error) {
				return core.JobPage{}, core.ErrInvalid
			}}
		}},
		{"a listed job loses its correlation id", "CorrelationID", ": list: correlation id", func(s core.Store) core.Store {
			return &faulty{Store: s, listJobs: func(f core.JobFilter) (core.JobPage, error) {
				page, err := s.ListJobs(ctx, f)
				for i := range page.Jobs {
					page.Jobs[i].CorrelationID = ""
				}
				return page, err
			}}
		}},
		{"a retried job is returned without its correlation id", "CorrelationID", ": retry: correlation id", func(s core.Store) core.Store {
			return &faulty{Store: s, retry: func(in core.RetryTaskInput) (core.Transition, error) {
				tr, err := s.RetryTask(ctx, in)
				tr.Job.CorrelationID = ""
				return tr, err
			}}
		}},
		{"a retried job reads without its correlation id", "CorrelationID", ": read after retry: correlation id", func(s core.Store) core.Store {
			return &faulty{Store: s, getJob: func(id string) (core.Job, error) {
				j, err := s.GetJob(ctx, id)
				if a, ok := lastAttempt(ctx, s, id, 0); ok && !a.Open() {
					j.CorrelationID = ""
				}
				return j, err
			}}
		}},
		{"a repeated claim extends the lease", "ClaimRepeated", "repeated claim: job changed", func(s core.Store) core.Store {
			return &faulty{Store: s, claimTask: func(in core.ClaimTaskInput) (core.ClaimResult, error) {
				res, err := s.ClaimTask(ctx, in)
				if err == nil && res.Transition.Repeated {
					_, _ = s.HeartbeatTask(ctx, core.HeartbeatTaskInput{
						JobID: in.JobID, Index: in.Index, Attempt: res.Transition.Attempt().Number,
						Sequence: wakeSeq(ctx, s, in.JobID, in.Index), Now: in.Now,
					})
				}
				return res, err
			}}
		}},
		{"the previous heartbeat is dated at its attempt's claim", "ClaimPreviousHeartbeat", "previous heartbeat =", func(s core.Store) core.Store {
			return &faulty{Store: s, claimTask: func(in core.ClaimTaskInput) (core.ClaimResult, error) {
				res, err := s.ClaimTask(ctx, in)
				if hb := res.PreviousHeartbeat; hb != nil {
					a := res.Transition.Task().Attempts
					res.PreviousHeartbeat = &core.Heartbeat{At: a[len(a)-2].Started, Payload: hb.Payload}
				}
				return res, err
			}}
		}},
		{"a claim not granted writes", "ClaimOutcomes", "another namespace: job changed", func(s core.Store) core.Store {
			return &faulty{Store: s, claimTask: func(in core.ClaimTaskInput) (core.ClaimResult, error) {
				res, err := s.ClaimTask(ctx, in)
				if err == nil && res.Outcome != core.ClaimGranted {
					bump(ctx, s, in.JobID, in.Index)
				}
				return res, err
			}}
		}},
		{"a claim ignores its namespace", "ClaimOutcomes", "another namespace: ClaimTask", func(s core.Store) core.Store {
			return &faulty{Store: s, claimTask: func(in core.ClaimTaskInput) (core.ClaimResult, error) {
				if j, err := s.GetJob(ctx, in.JobID); err == nil {
					if spec, err := s.GetJobSpec(ctx, j.SpecID); err == nil && in.Index < len(spec.Tasks) {
						in.Namespace = spec.Tasks[in.Index].Namespace
					}
				}
				return s.ClaimTask(ctx, in)
			}}
		}},
		{"a claim accepts a newer sequence", "ClaimOutcomes", "another sequence: ClaimTask", func(s core.Store) core.Store {
			return &faulty{Store: s, claimTask: func(in core.ClaimTaskInput) (core.ClaimResult, error) {
				in.Sequence = acceptNewer(in.Sequence, wakeSeq(ctx, s, in.JobID, in.Index))
				return s.ClaimTask(ctx, in)
			}}
		}},
		{"a claim of a waiting task is refused", "ClaimOutcomes", "a waiting task: ClaimTask", func(s core.Store) core.Store {
			return &faulty{Store: s, claimTask: func(in core.ClaimTaskInput) (core.ClaimResult, error) {
				res, err := s.ClaimTask(ctx, in)
				if err == nil && res.Outcome == core.ClaimStale && res.Transition.Task().State == core.TaskWaiting {
					res.Outcome = core.ClaimRefused
				}
				return res, err
			}}
		}},
		{"a leased claim reads stale", "ClaimOutcomes", "a leased task: ClaimTask", rewriteClaim(core.ClaimLeased, core.ClaimStale)},
		{"a lapsed claim reads leased", "ClaimOutcomes", "a lapsed lease: ClaimTask", rewriteClaim(core.ClaimLapsed, core.ClaimLeased)},
		{"a claim not due reads stale", "ClaimOutcomes", "a task due later: ClaimTask", rewriteClaim(core.ClaimNotDue, core.ClaimStale)},
		{"a finished claim reads stale", "ClaimOutcomes", "a succeeded task: ClaimTask", rewriteClaim(core.ClaimFinished, core.ClaimStale)},
		{"a claim of a missing task hides ErrNotFound", "ClaimOutcomes", "ClaimTask of a missing task: error", claimHidesNotFound(true)},
		{"a claim of a missing job hides ErrNotFound", "ClaimOutcomes", "ClaimTask of a missing job: error", claimHidesNotFound(false)},
		{"HeartbeatTask hides ErrStaleAttempt", "StaleAttempt", "another attempt: HeartbeatTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, heartbeat: func(in core.HeartbeatTaskInput) (core.Transition, error) {
				tr, err := s.HeartbeatTask(ctx, in)
				return tr, hide(err, core.ErrStaleAttempt)
			}}
		}},
		{"CompleteTask hides ErrStaleAttempt", "StaleAttempt", "another attempt: CompleteTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, complete: func(in core.CompleteTaskInput) (core.Transition, error) {
				tr, err := s.CompleteTask(ctx, in)
				return tr, hide(err, core.ErrStaleAttempt)
			}}
		}},
		{"RetryTask hides ErrStaleAttempt", "StaleAttempt", "another attempt: RetryTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, retry: func(in core.RetryTaskInput) (core.Transition, error) {
				tr, err := s.RetryTask(ctx, in)
				return tr, hide(err, core.ErrStaleAttempt)
			}}
		}},
		{"FailTask hides ErrStaleAttempt", "StaleAttempt", "another attempt: FailTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, fail: func(in core.FailTaskInput) (core.Transition, error) {
				tr, err := s.FailTask(ctx, in)
				return tr, hide(err, core.ErrStaleAttempt)
			}}
		}},
		{"TimeOutTask hides ErrStaleAttempt", "StaleAttempt", "another attempt: TimeOutTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, timeOut: func(in core.TimeOutTaskInput) (core.Transition, error) {
				tr, err := s.TimeOutTask(ctx, in)
				return tr, hide(err, core.ErrStaleAttempt)
			}}
		}},
		{"a lapsed lease times out any attempt number", "StaleAttempt", "another attempt: TimeOutTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, timeOut: func(in core.TimeOutTaskInput) (core.Transition, error) {
				if a, ok := lastAttempt(ctx, s, in.JobID, in.Index); ok && a.Open() && !in.Now.Before(a.LeaseUntil) {
					in.Attempt = a.Number
				}
				return s.TimeOutTask(ctx, in)
			}}
		}},
		{"a heartbeat ignores its attempt number", "StaleAttempt", "another attempt: HeartbeatTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, heartbeat: func(in core.HeartbeatTaskInput) (core.Transition, error) {
				if a, ok := lastAttempt(ctx, s, in.JobID, in.Index); ok {
					in.Attempt = a.Number
				}
				return s.HeartbeatTask(ctx, in)
			}}
		}},
		{"a heartbeat accepts a newer sequence", "StaleAttempt", "another sequence: HeartbeatTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, heartbeat: func(in core.HeartbeatTaskInput) (core.Transition, error) {
				in.Sequence = acceptNewer(in.Sequence, wakeSeq(ctx, s, in.JobID, in.Index))
				return s.HeartbeatTask(ctx, in)
			}}
		}},
		{"a heartbeat of an ended attempt succeeds", "StaleAttempt", "an ended attempt: HeartbeatTask: error", func(s core.Store) core.Store {
			return &faulty{Store: s, heartbeat: func(in core.HeartbeatTaskInput) (core.Transition, error) {
				if a, ok := lastAttempt(ctx, s, in.JobID, in.Index); ok && a.Number == in.Attempt && !a.Open() {
					return core.Transition{}, nil
				}
				return s.HeartbeatTask(ctx, in)
			}}
		}},
		{"a success is dated at its claim", "Complete", "completed task =", func(s core.Store) core.Store {
			return &faulty{Store: s, complete: func(in core.CompleteTaskInput) (core.Transition, error) {
				if a, ok := lastAttempt(ctx, s, in.JobID, in.Index); ok {
					in.Now = a.Started
				}
				return s.CompleteTask(ctx, in)
			}}
		}},
		{"a retry that fails the task saves its asked Wake-up", "Retry", "failed task wake-up", func(s core.Store) core.Store {
			return &faulty{Store: s, retry: func(in core.RetryTaskInput) (core.Transition, error) {
				tr, err := s.RetryTask(ctx, in)
				if err == nil && tr.Task().State == core.TaskFailed && in.RetryAfter > 0 {
					_ = s.ReplaceTaskWakeup(ctx, core.ReplaceTaskWakeupInput{
						JobID: in.JobID, Index: in.Index, ExpectedSeq: wakeSeq(ctx, s, in.JobID, in.Index),
						NewSeq: in.WakeSeq, Handle: in.WakeHandle, WakeAt: in.WakeAt,
					})
				}
				return tr, err
			}}
		}},
		{"GetTaskResult hides ErrNotSucceeded", "Result", "GetTaskResult of a pending task: error", func(s core.Store) core.Store {
			return &faulty{Store: s, getTaskResult: func(job string, index int) (json.RawMessage, error) {
				r, err := s.GetTaskResult(ctx, job, index)
				return r, hide(err, core.ErrNotSucceeded)
			}}
		}},
		{"GetTaskResult of a missing task hides ErrNotFound", "Result", "GetTaskResult of a missing task: error", resultHidesNotFound(true)},
		{"GetTaskResult of a missing job hides ErrNotFound", "Result", "GetTaskResult of a missing job: error", resultHidesNotFound(false)},
		{"a second success report is accepted", "Result", "a second success report: error", func(s core.Store) core.Store {
			return &faulty{Store: s, complete: func(in core.CompleteTaskInput) (core.Transition, error) {
				if a, ok := lastAttempt(ctx, s, in.JobID, in.Index); ok && a.Number == in.Attempt && a.Outcome == core.OutcomeSucceeded {
					return core.Transition{}, nil
				}
				return s.CompleteTask(ctx, in)
			}}
		}},
		{"a success without a result reads null", "Result", "GetTaskResult of a success without a result: error", func(s core.Store) core.Store {
			return &faulty{Store: s, getTaskResult: func(job string, index int) (json.RawMessage, error) {
				r, err := s.GetTaskResult(ctx, job, index)
				if errors.Is(err, core.ErrNoResult) {
					return json.RawMessage("null"), nil
				}
				return r, err
			}}
		}},
		{"a replace accepts a newer sequence", "ReplaceTaskWakeup", "ReplaceTaskWakeup on another sequence: error", func(s core.Store) core.Store {
			return &faulty{Store: s, replace: func(in core.ReplaceTaskWakeupInput) error {
				in.ExpectedSeq = acceptNewer(in.ExpectedSeq, wakeSeq(ctx, s, in.JobID, in.Index))
				return s.ReplaceTaskWakeup(ctx, in)
			}}
		}},
		{"a stale replace still writes", "ReplaceTaskWakeup", "ReplaceTaskWakeup on another sequence: job changed", func(s core.Store) core.Store {
			return &faulty{Store: s, replace: func(in core.ReplaceTaskWakeupInput) error {
				err := s.ReplaceTaskWakeup(ctx, in)
				if errors.Is(err, core.ErrStaleAttempt) {
					in.ExpectedSeq = wakeSeq(ctx, s, in.JobID, in.Index)
					_ = s.ReplaceTaskWakeup(ctx, in)
				}
				return err
			}}
		}},
		{"a replace of a missing task hides ErrNotFound", "ReplaceTaskWakeup", "ReplaceTaskWakeup of a missing task: error", replaceHidesNotFound(true)},
		{"a replace of a missing job hides ErrNotFound", "ReplaceTaskWakeup", "ReplaceTaskWakeup of a missing job: error", replaceHidesNotFound(false)},
		{"an oversized result hides ErrResultTooLarge", "Rollback", "CompleteTask with an oversized result: error", func(s core.Store) core.Store {
			return &faulty{Store: s, complete: func(in core.CompleteTaskInput) (core.Transition, error) {
				tr, err := s.CompleteTask(ctx, in)
				return tr, hide(err, core.ErrResultTooLarge)
			}}
		}},
		{"an oversized result still writes", "Rollback", "CompleteTask with an oversized result: job changed", func(s core.Store) core.Store {
			return &faulty{Store: s, complete: func(in core.CompleteTaskInput) (core.Transition, error) {
				tr, err := s.CompleteTask(ctx, in)
				if errors.Is(err, core.ErrResultTooLarge) {
					bump(ctx, s, in.JobID, in.Index)
				}
				return tr, err
			}}
		}},
		{"an oversized heartbeat hides ErrResultTooLarge", "Rollback", "HeartbeatTask with an oversized payload: error", func(s core.Store) core.Store {
			return &faulty{Store: s, heartbeat: func(in core.HeartbeatTaskInput) (core.Transition, error) {
				tr, err := s.HeartbeatTask(ctx, in)
				return tr, hide(err, core.ErrResultTooLarge)
			}}
		}},
		{"an oversized heartbeat still writes", "Rollback", "HeartbeatTask with an oversized payload: job changed", func(s core.Store) core.Store {
			return &faulty{Store: s, heartbeat: func(in core.HeartbeatTaskInput) (core.Transition, error) {
				tr, err := s.HeartbeatTask(ctx, in)
				if errors.Is(err, core.ErrResultTooLarge) {
					bump(ctx, s, in.JobID, in.Index)
				}
				return tr, err
			}}
		}},
	}
}

// hide returns, when err matches target, an error with err's text that matches no sentinel.
func hide(err, target error) error {
	if errors.Is(err, target) {
		return errors.New("hidden: " + err.Error())
	}
	return err
}

// asOnly is a DuplicateKeyError that errors.As finds and that matches no sentinel for errors.Is.
type asOnly struct{ d *core.DuplicateKeyError }

func (a asOnly) Error() string { return a.d.Error() }

func (a asOnly) As(target any) bool {
	p, ok := target.(**core.DuplicateKeyError)
	if ok {
		*p = a.d
	}
	return ok
}

// acceptNewer returns stored for a sequence number newer than it, as a Store that fences on order
// instead of equality does, and got otherwise.
func acceptNewer(got, stored int64) int64 {
	if got > stored {
		return stored
	}
	return got
}

// wakeSeq returns the stored WakeSeq of the Task at index, or 0 when there is none.
func wakeSeq(ctx context.Context, s core.Store, jobID string, index int) int64 {
	j, err := s.GetJob(ctx, jobID)
	if err != nil || index >= len(j.Tasks) {
		return 0
	}
	return j.Tasks[index].WakeSeq
}

// lastAttempt returns the last Attempt of the Task at index, and false when it has none.
func lastAttempt(ctx context.Context, s core.Store, jobID string, index int) (core.Attempt, bool) {
	j, err := s.GetJob(ctx, jobID)
	if err != nil || index >= len(j.Tasks) || len(j.Tasks[index].Attempts) == 0 {
		return core.Attempt{}, false
	}
	a := j.Tasks[index].Attempts
	return a[len(a)-1], true
}

// bump writes a new Wake-up sequence number to the Task at index, a write the suite sees as a
// changed Job.
func bump(ctx context.Context, s core.Store, jobID string, index int) {
	seq := wakeSeq(ctx, s, jobID, index)
	_ = s.ReplaceTaskWakeup(ctx, core.ReplaceTaskWakeupInput{
		JobID: jobID, Index: index, ExpectedSeq: seq, NewSeq: seq + 1_000_000, Handle: "fault",
	})
}

// faulty is a Store that runs the fault in each set field in place of that method of the
// wrapped Store.
type faulty struct {
	core.Store
	getJob        func(id string) (core.Job, error)
	getJobSpec    func(id string) (core.JobSpec, error)
	listJobs      func(core.JobFilter) (core.JobPage, error)
	getTaskResult func(job string, index int) (json.RawMessage, error)
	createJob     func(core.CreateJobInput) (core.Job, error)
	claimTask     func(core.ClaimTaskInput) (core.ClaimResult, error)
	heartbeat     func(core.HeartbeatTaskInput) (core.Transition, error)
	complete      func(core.CompleteTaskInput) (core.Transition, error)
	retry         func(core.RetryTaskInput) (core.Transition, error)
	fail          func(core.FailTaskInput) (core.Transition, error)
	timeOut       func(core.TimeOutTaskInput) (core.Transition, error)
	replace       func(core.ReplaceTaskWakeupInput) error
}

func (f *faulty) GetJob(ctx context.Context, id string) (core.Job, error) {
	if f.getJob != nil {
		return f.getJob(id)
	}
	return f.Store.GetJob(ctx, id)
}

func (f *faulty) GetJobSpec(ctx context.Context, id string) (core.JobSpec, error) {
	if f.getJobSpec != nil {
		return f.getJobSpec(id)
	}
	return f.Store.GetJobSpec(ctx, id)
}

func (f *faulty) ListJobs(ctx context.Context, filter core.JobFilter) (core.JobPage, error) {
	if f.listJobs != nil {
		return f.listJobs(filter)
	}
	return f.Store.ListJobs(ctx, filter)
}

func (f *faulty) GetTaskResult(ctx context.Context, job string, index int) (json.RawMessage, error) {
	if f.getTaskResult != nil {
		return f.getTaskResult(job, index)
	}
	return f.Store.GetTaskResult(ctx, job, index)
}

func (f *faulty) CreateJob(ctx context.Context, in core.CreateJobInput) (core.Job, error) {
	if f.createJob != nil {
		return f.createJob(in)
	}
	return f.Store.CreateJob(ctx, in)
}

func (f *faulty) ClaimTask(ctx context.Context, in core.ClaimTaskInput) (core.ClaimResult, error) {
	if f.claimTask != nil {
		return f.claimTask(in)
	}
	return f.Store.ClaimTask(ctx, in)
}

func (f *faulty) HeartbeatTask(ctx context.Context, in core.HeartbeatTaskInput) (core.Transition, error) {
	if f.heartbeat != nil {
		return f.heartbeat(in)
	}
	return f.Store.HeartbeatTask(ctx, in)
}

func (f *faulty) CompleteTask(ctx context.Context, in core.CompleteTaskInput) (core.Transition, error) {
	if f.complete != nil {
		return f.complete(in)
	}
	return f.Store.CompleteTask(ctx, in)
}

func (f *faulty) RetryTask(ctx context.Context, in core.RetryTaskInput) (core.Transition, error) {
	if f.retry != nil {
		return f.retry(in)
	}
	return f.Store.RetryTask(ctx, in)
}

func (f *faulty) FailTask(ctx context.Context, in core.FailTaskInput) (core.Transition, error) {
	if f.fail != nil {
		return f.fail(in)
	}
	return f.Store.FailTask(ctx, in)
}

func (f *faulty) TimeOutTask(ctx context.Context, in core.TimeOutTaskInput) (core.Transition, error) {
	if f.timeOut != nil {
		return f.timeOut(in)
	}
	return f.Store.TimeOutTask(ctx, in)
}

func (f *faulty) ReplaceTaskWakeup(ctx context.Context, in core.ReplaceTaskWakeupInput) error {
	if f.replace != nil {
		return f.replace(in)
	}
	return f.Store.ReplaceTaskWakeup(ctx, in)
}
