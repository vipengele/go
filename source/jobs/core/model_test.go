package core

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func validSpec() JobSpec {
	return JobSpec{Name: "nightly", Tags: []string{"env:prod"}, Tasks: []TaskSpec{{Namespace: "billing", Kind: "invoice.send"}}}
}

// bigPayload returns a JSON string of n bytes, quotes included.
func bigPayload(n int) []byte { return []byte(`"` + strings.Repeat("x", n-2) + `"`) }

func TestJobSpecValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*JobSpec)
		valid  bool
	}{
		{"valid", func(*JobSpec) {}, true},
		{"empty tag value", func(s *JobSpec) { s.Tags = []string{"k:"} }, true},
		{"tag without colon", func(s *JobSpec) { s.Tags = []string{"k"} }, false},
		{"tag with empty key", func(s *JobSpec) { s.Tags = []string{":v"} }, false},
		{"tag key too long", func(s *JobSpec) { s.Tags = []string{strings.Repeat("k", 101) + ":v"} }, false},
		{"tag value too long", func(s *JobSpec) { s.Tags = []string{"k:" + strings.Repeat("v", 201)} }, false},
		{"key too long", func(s *JobSpec) { s.Key = strings.Repeat("k", 201) }, false},
		{"name too long", func(s *JobSpec) { s.Name = strings.Repeat("n", 201) }, false},
		{"max name", func(s *JobSpec) { s.Name = strings.Repeat("n", 200) }, true},
		{"max key", func(s *JobSpec) { s.Key = strings.Repeat("k", 200) }, true},
		{"max tag key and value", func(s *JobSpec) { s.Tags = []string{strings.Repeat("k", 100) + ":" + strings.Repeat("v", 200)} }, true},
		{"max task name", func(s *JobSpec) { s.Tasks[0].Name = strings.Repeat("n", 200) }, true},
		{"task name too long", func(s *JobSpec) { s.Tasks[0].Name = strings.Repeat("n", 201) }, false},
		{"max kind", func(s *JobSpec) { s.Tasks[0].Kind = strings.Repeat("k", 100) }, true},
		{"every ident character class at its bounds", func(s *JobSpec) { s.Tasks[0].Kind = "azAZ09._-" }, true},
		{"max tags", func(s *JobSpec) { s.Tags = slices.Repeat([]string{"k:v"}, MaxTags) }, true},
		{"too many tags", func(s *JobSpec) { s.Tags = slices.Repeat([]string{"k:v"}, MaxTags+1) }, false},
		{"max tasks", func(s *JobSpec) { s.Tasks = slices.Repeat(s.Tasks, MaxTasks) }, true},
		{"too many tasks", func(s *JobSpec) { s.Tasks = slices.Repeat(s.Tasks, MaxTasks+1) }, false},
		{"max payload", func(s *JobSpec) { s.Tasks[0].Payload = bigPayload(DefaultMaxPayloadBytes) }, true},
		{"payload too large", func(s *JobSpec) { s.Tasks[0].Payload = bigPayload(DefaultMaxPayloadBytes + 1) }, false},
		{"no tasks", func(s *JobSpec) { s.Tasks = nil }, false},
		{"bad namespace", func(s *JobSpec) { s.Tasks[0].Namespace = "a b" }, false},
		{"empty kind", func(s *JobSpec) { s.Tasks[0].Kind = "" }, false},
		{"kind too long", func(s *JobSpec) { s.Tasks[0].Kind = strings.Repeat("k", 101) }, false},
		{"negative timeout", func(s *JobSpec) { s.Tasks[0].Timeout = -time.Second }, false},
		{"max timeout", func(s *JobSpec) { s.Tasks[0].Timeout = MaxTimeout }, true},
		{"timeout too long", func(s *JobSpec) { s.Tasks[0].Timeout = MaxTimeout + 1 }, false},
		{"max backoff initial", func(s *JobSpec) { s.Tasks[0].Backoff.Initial = MaxBackoff }, true},
		{"backoff initial too long", func(s *JobSpec) { s.Tasks[0].Backoff.Initial = MaxBackoff + 1 }, false},
		{"max backoff max", func(s *JobSpec) { s.Tasks[0].Backoff.Max = MaxBackoff }, true},
		{"backoff max too long", func(s *JobSpec) { s.Tasks[0].Backoff.Max = MaxBackoff + 1 }, false},
		{"negative attempts", func(s *JobSpec) { s.Tasks[0].MaxAttempts = -1 }, false},
		{"negative backoff factor", func(s *JobSpec) { s.Tasks[0].Backoff.Factor = -1 }, false},
		{"invalid payload", func(s *JobSpec) { s.Tasks[0].Payload = []byte("{") }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validSpec()
			tt.mutate(&s)
			err := s.Validate()
			if tt.valid && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
			if !tt.valid && !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestNamespaceValidate(t *testing.T) {
	if err := (Namespace{Name: "a.b_c-d", Address: "https://x"}).Validate(); err != nil {
		t.Fatalf("valid namespace: %v", err)
	}
	for _, n := range []Namespace{{Name: "a", Address: ""}, {Name: "", Address: "x"}, {Name: "a/b", Address: "x"}} {
		if err := n.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("Validate(%+v) = %v, want ErrInvalid", n, err)
		}
	}
}

func TestDisplayName(t *testing.T) {
	if got := (Job{}).DisplayName("report"); got != "report" {
		t.Errorf("one-off = %q", got)
	}
	if got := (Job{Number: 7}).DisplayName("report"); got != "report #7" {
		t.Errorf("scheduled = %q", got)
	}
}

func TestTaskEffective(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	exec := func(lease time.Time, ended time.Time) Task {
		return Task{State: TaskExecuting, Attempts: []Attempt{{Number: 1, LeaseUntil: lease, Ended: ended}}}
	}
	tests := []struct {
		name string
		task Task
		want TaskState
	}{
		{"lapsed lease", exec(now.Add(-time.Second), time.Time{}), TaskTimedOut},
		{"lease at now", exec(now, time.Time{}), TaskTimedOut},
		{"lease one tick after now", exec(now.Add(time.Nanosecond), time.Time{}), TaskExecuting},
		{"live lease", exec(now.Add(time.Second), time.Time{}), TaskExecuting},
		{"closed attempt", exec(now.Add(-time.Second), now), TaskExecuting},
		{"no attempts", Task{State: TaskExecuting}, TaskExecuting},
		{"pending", Task{State: TaskPending}, TaskPending},
	}
	for _, tt := range tests {
		if got := tt.task.Effective(now); got != tt.want {
			t.Errorf("%s: Effective = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestDuplicateErrors(t *testing.T) {
	err := fmt.Errorf("create: %w", &DuplicateKeyError{Key: "k", JobID: "j1"})
	if !errors.Is(err, ErrConflict) {
		t.Error("DuplicateKeyError does not match ErrConflict")
	}
	var dk *DuplicateKeyError
	if !errors.As(err, &dk) || dk.JobID != "j1" {
		t.Errorf("As = %+v", dk)
	}
	err = fmt.Errorf("create: %w", &DuplicateNameError{Name: "n", ScheduleID: "s1"})
	if !errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
		t.Error("DuplicateNameError Is mismatch")
	}
	var dn *DuplicateNameError
	if !errors.As(err, &dn) || dn.ScheduleID != "s1" {
		t.Errorf("As = %+v", dn)
	}
}
