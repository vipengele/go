package github

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
)

func TestCommitStatuses(t *testing.T) {
	c, requests := answering(t, `[
		{"id": 2, "context": "ci", "state": "success", "description": "Passed",
			"target_url": "https://ci.example.com/2", "created_at": "2026-01-02T03:04:05Z"},
		{"id": 1, "context": "ci", "state": "pending", "description": null, "target_url": null}
	]`)

	got, err := c.CommitStatuses(t.Context(), "o", "r", "a/b?c", ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []CommitStatus{
		{
			Context: "ci", State: "success", Description: "Passed", TargetURL: "https://ci.example.com/2",
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		{Context: "ci", State: "pending"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CommitStatuses() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/commits/a%2Fb%3Fc/statuses?page=1&per_page=100")
}

func TestCommitStatusesPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, `[{"context": "ci"}]`, linkToNext)

	got, err := c.CommitStatuses(t.Context(), "o", "r", "abc", ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}

func TestCombinedStatus(t *testing.T) {
	c, requests := answering(t, `{"state": "failure", "sha": "abc", "total_count": 2, "statuses": [
		{"id": 2, "context": "ci", "state": "failure", "description": "Failed",
			"target_url": "https://ci.example.com/2", "created_at": "2026-01-02T03:04:05Z"},
		{"id": 1, "context": "lint", "state": "success", "description": null, "target_url": null}
	]}`)

	got, err := c.CombinedStatus(t.Context(), "o", "r", "a/b?c", ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := &CombinedStatus{State: "failure", Statuses: []CommitStatus{
		{
			Context: "ci", State: "failure", Description: "Failed", TargetURL: "https://ci.example.com/2",
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		{Context: "lint", State: "success"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CombinedStatus() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/commits/a%2Fb%3Fc/status?page=1&per_page=100")
}

func TestCombinedStatusWithAStateThatChangesBetweenPagesIsAnError(t *testing.T) {
	var pages atomic.Int32

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		state := "pending"
		if pages.Add(1) > 1 {
			state = "success"
		}

		w.Header().Set("Link", linkToNext)
		_, _ = io.WriteString(w, `{"state": "`+state+`", "total_count": 2, "statuses": [{"context": "ci"}]}`)
	}))
	t.Cleanup(s.Close)

	c, err := NewReadClient("tool", "", WithAPIURL(s.URL), WithLogger(logging.Discard()))
	if err != nil {
		t.Fatal(err)
	}

	got, err := c.CombinedStatus(t.Context(), "o", "r", "abc", ListOptions{PageSize: 1})

	var incomplete *IncompleteListError
	if got != nil || !errors.As(err, &incomplete) || incomplete.Changed != "state" {
		t.Errorf("CombinedStatus() = %+v, %v, want an *IncompleteListError for the state", got, err)
	}
}

func TestCombinedStatusPastThePageLimitIsAnError(t *testing.T) {
	c, _ := answering(t, `{"state": "success", "total_count": 2, "statuses": [{"context": "ci"}]}`)

	got, err := c.CombinedStatus(t.Context(), "o", "r", "abc", ListOptions{PageSize: 1, MaxPages: 1})

	var limit *PageLimitError
	if got != nil || !errors.As(err, &limit) {
		t.Errorf("CombinedStatus() = %+v, %v, want a *PageLimitError", got, err)
	}
}
