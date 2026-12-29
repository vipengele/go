package github

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
)

func TestPullRequest(t *testing.T) {
	c, requests := answering(t, `{
		"number": 7, "state": "open", "merged": false, "merged_at": null, "draft": true,
		"title": "Add it", "body": null,
		"base": {"ref": "main", "sha": "aaa", "repo": {"full_name": "o/r"}},
		"head": {"ref": "topic", "sha": "bbb", "repo": null},
		"stack": {"id": 9, "number": 3, "position": 2, "size": 2, "base": {"ref": "main", "sha": "ccc"}}
	}`)

	got, err := c.PullRequest(t.Context(), "o", "r", 7)
	if err != nil {
		t.Fatal(err)
	}

	want := &PullRequest{
		State: "open",
		Draft: true,
		Title: "Add it",
		Base:  Branch{Ref: "main", SHA: "aaa", Repo: Repository{FullName: "o/r"}},
		Head:  Branch{Ref: "topic", SHA: "bbb"},
		Stack: &StackRef{Number: 3, Base: Branch{Ref: "main", SHA: "ccc"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PullRequest() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/pulls/7")
}

func TestAPullRequestOutsideAStackHasNone(t *testing.T) {
	for _, body := range []string{`{"merged": true}`, `{"merged": true, "stack": null}`} {
		c, _ := answering(t, body)

		got, err := c.PullRequest(t.Context(), "o", "r", 7)
		if err != nil || !got.Merged || got.Stack != nil {
			t.Errorf("%s: PullRequest() = %+v, %v", body, got, err)
		}
	}
}

func TestPullRequestStack(t *testing.T) {
	c, requests := answering(t, `{
		"id": 9, "number": 3, "open": true, "base": {"ref": "main"},
		"pull_requests": [
			{"number": 6, "state": "closed", "draft": false, "merged_at": "2026-01-02T03:04:05Z",
				"head": {"ref": "one", "sha": "aaa"}},
			{"number": 7, "state": "open", "draft": false, "merged_at": null,
				"head": {"ref": "two", "sha": "bbb"}}
		]
	}`)

	got, err := c.PullRequestStack(t.Context(), "o", "r", 3)
	if err != nil {
		t.Fatal(err)
	}

	want := &PullRequestStack{
		Open: true,
		Base: Branch{Ref: "main"},
		PullRequests: []StackedPullRequest{
			{Number: 6, State: "closed", MergedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Head: Branch{Ref: "one", SHA: "aaa"}},
			{Number: 7, State: "open", Head: Branch{Ref: "two", SHA: "bbb"}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PullRequestStack() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/stacks/3")
}

func TestAStackWithoutItsPullRequestsIsAnError(t *testing.T) {
	for _, body := range []string{`null`, `{"open": true}`, `{"open": true, "pull_requests": null}`} {
		c, _ := answering(t, body)

		if got, err := c.PullRequestStack(t.Context(), "o", "r", 3); got != nil || err == nil {
			t.Errorf("%s: PullRequestStack() = %+v, %v", body, got, err)
		}
	}
}

func TestPullRequestFiles(t *testing.T) {
	c, requests := answering(t, `[
		{"sha": null, "filename": "new.go", "status": "renamed", "previous_filename": "old.go"},
		{"sha": "aaa", "filename": "a.go", "status": "added"}
	]`)

	got, err := c.PullRequestFiles(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []PullRequestFile{
		{Filename: "new.go", PreviousFilename: "old.go", Status: "renamed"},
		{Filename: "a.go", Status: "added"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PullRequestFiles() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/pulls/7/files?page=1&per_page=100")
}

func TestPullRequestFilesPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, `[{"filename": "a.go"}]`, linkToNext)

	got, err := c.PullRequestFiles(t.Context(), "o", "r", 7, ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}

// GitHub ends the list at 3000 files with no sign of the others.
func TestPullRequestFilesAtGitHubsCapAreAnError(t *testing.T) {
	for count, cut := range map[int]bool{2999: false, 3000: true} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			size := max(0, min(100, count-(page-1)*100))
			if page*100 < count {
				w.Header().Set("Link", linkToNext)
			}

			_, _ = io.WriteString(w, "["+strings.TrimSuffix(strings.Repeat("{},", size), ",")+"]")
		}))
		t.Cleanup(s.Close)

		c, err := NewReadClient("tool", "", WithAPIURL(s.URL), WithLogger(logging.Discard()))
		if err != nil {
			t.Fatal(err)
		}

		got, err := c.PullRequestFiles(t.Context(), "o", "r", 7, ListOptions{})
		if (err != nil) != cut || cut && got != nil || !cut && len(got) != count {
			t.Errorf("%d files: %d returned, err = %v", count, len(got), err)
		}

		var incomplete *IncompleteListError

		wantIncomplete := IncompleteListError{Path: "/repos/o/r/pulls/7/files", Limit: 3000}
		if cut && (!errors.As(err, &incomplete) || *incomplete != wantIncomplete) {
			t.Errorf("%d files: err = %v, want %+v", count, err, wantIncomplete)
		}
	}
}
