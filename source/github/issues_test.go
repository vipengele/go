package github

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
)

const issueAnswer = `{
	"id": 100, "number": 7, "title": "Broken", "body": "It breaks", "state": "closed",
	"state_reason": "completed", "user": {"login": "octocat", "type": "User"},
	"labels": [{"id": 1, "name": "bug", "color": "f29513", "description": null}],
	"repository_url": "https://api.github.com/repos/other/repo",
	"html_url": "https://github.com/other/repo/issues/7",
	"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z"
}`

const barePullRequestAnswer = `{
	"id": 101, "number": 8, "title": "Fix", "body": null, "state": "open", "state_reason": null,
	"user": null, "labels": [], "repository_url": "https://github.example.com/api/v3/repos/o/r",
	"pull_request": {"url": "https://github.example.com/api/v3/repos/o/r/pulls/8", "merged_at": null}
}`

func wantedIssue() Issue {
	return Issue{
		ID: 100, Number: 7, Title: "Broken", Body: "It breaks", State: "closed", StateReason: "completed",
		Author:     Actor{Login: "octocat", Type: "User"},
		Labels:     []Label{{Name: "bug", Color: "f29513"}},
		URL:        "https://github.com/other/repo/issues/7",
		CreatedAt:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		UpdatedAt:  time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC),
		Repository: Repository{FullName: "other/repo"},
	}
}

func wantedPullRequestIssue() Issue {
	return Issue{
		ID: 101, Number: 8, Title: "Fix", State: "open", Labels: []Label{},
		Repository: Repository{FullName: "o/r"}, IsPullRequest: true,
	}
}

func TestIssue(t *testing.T) {
	for body, want := range map[string]Issue{issueAnswer: wantedIssue(), barePullRequestAnswer: wantedPullRequestIssue()} {
		c, requests := answering(t, body)

		got, err := c.Issue(t.Context(), "o", "r", 7)
		if err != nil {
			t.Fatal(err)
		}

		if !reflect.DeepEqual(*got, want) {
			t.Errorf("Issue() = %+v, want %+v", *got, want)
		}

		wantRequest(t, requests, "GET /repos/o/r/issues/7")
	}
}

func TestParentIssue(t *testing.T) {
	c, requests := answering(t, issueAnswer)

	got, err := c.ParentIssue(t.Context(), "o", "r", 9)
	if err != nil {
		t.Fatal(err)
	}

	if want := wantedIssue(); !reflect.DeepEqual(*got, want) {
		t.Errorf("ParentIssue() = %+v, want %+v", *got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/issues/9/parent")
}

func TestAnIssueWithoutAParentIsNotFound(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message": "Not Found"}`)
	}))
	t.Cleanup(s.Close)

	c, err := NewReadClient("tool", "", WithAPIURL(s.URL), WithLogger(logging.Discard()))
	if err != nil {
		t.Fatal(err)
	}

	if got, err := c.ParentIssue(t.Context(), "o", "r", 9); got != nil || !errors.Is(err, ErrNotFound) {
		t.Errorf("ParentIssue() = %+v, %v, want ErrNotFound", got, err)
	}
}

func TestListsOfIssues(t *testing.T) {
	for name, tc := range map[string]struct {
		list    func(*ReadClient, ListOptions) ([]Issue, error)
		request string
	}{
		"Issues": {
			func(c *ReadClient, o ListOptions) ([]Issue, error) {
				return c.Issues(t.Context(), "o", "r", "", nil, o)
			},
			"GET /repos/o/r/issues?page=1&per_page=",
		},
		"Issues filtered": {
			func(c *ReadClient, o ListOptions) ([]Issue, error) {
				return c.Issues(t.Context(), "o", "r", "all", []string{"good first issue", "a&b=c#d"}, o)
			},
			"GET /repos/o/r/issues?labels=good+first+issue%2Ca%26b%3Dc%23d&state=all&page=1&per_page=",
		},
		"BlockedBy": {
			func(c *ReadClient, o ListOptions) ([]Issue, error) { return c.BlockedBy(t.Context(), "o", "r", 9, o) },
			"GET /repos/o/r/issues/9/dependencies/blocked_by?page=1&per_page=",
		},
		"SubIssues": {
			func(c *ReadClient, o ListOptions) ([]Issue, error) { return c.SubIssues(t.Context(), "o", "r", 9, o) },
			"GET /repos/o/r/issues/9/sub_issues?page=1&per_page=",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, requests := answering(t, "["+issueAnswer+","+barePullRequestAnswer+"]")

			got, err := tc.list(c, ListOptions{})
			if err != nil {
				t.Fatal(err)
			}

			if want := []Issue{wantedIssue(), wantedPullRequestIssue()}; !reflect.DeepEqual(got, want) {
				t.Errorf("%s = %+v, want %+v", name, got, want)
			}

			wantRequest(t, requests, tc.request+"100")

			c, _ = answering(t, "["+issueAnswer+"]", linkToNext)
			got, err = tc.list(c, ListOptions{PageSize: 1, MaxPages: 1})
			wantPageLimit(t, len(got), err)
		})
	}
}

func TestALabelWithACommaIsRefusedBeforeAnythingIsSent(t *testing.T) {
	c, requests := answering(t, `[]`)

	if got, err := c.Issues(t.Context(), "o", "r", "", []string{"a,b"}, ListOptions{}); got != nil || err == nil {
		t.Errorf("Issues() = %+v, %v", got, err)
	}

	if got := requests(); len(got) != 0 {
		t.Errorf("requests = %q, want none", got)
	}
}

const commentAnswer = `{
	"id": 5000000000, "user": null, "body": null,
	"html_url": "https://github.com/o/r/issues/7#issuecomment-5000000000",
	"issue_url": "https://api.github.com/repos/o/r/issues/7",
	"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z"
}`

func TestAnIssueOrACommentOfAnotherShapeIsAnErrorAndSetsNothing(t *testing.T) {
	issue := Issue{Number: 1}
	err := json.Unmarshal([]byte(`{"number": 2, "repository_url": 3}`), &issue)

	var mismatch *json.UnmarshalTypeError
	if !errors.As(err, &mismatch) || !reflect.DeepEqual(issue, Issue{Number: 1}) {
		t.Errorf("Unmarshal() = %v with %+v, want a type error and an untouched issue", err, issue)
	}

	comment := IssueComment{ID: 1}
	err = json.Unmarshal([]byte(`{"id": 2, "issue_url": 3}`), &comment)

	mismatch = nil
	if !errors.As(err, &mismatch) || comment != (IssueComment{ID: 1}) {
		t.Errorf("Unmarshal() = %v with %+v, want a type error and an untouched comment", err, comment)
	}
}

func wantedComment() IssueComment {
	return IssueComment{
		ID: 5000000000, IssueNumber: 7,
		URL:       "https://github.com/o/r/issues/7#issuecomment-5000000000",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		UpdatedAt: time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC),
	}
}

func TestIssueComments(t *testing.T) {
	c, requests := answering(t, "["+commentAnswer+`, {"id": 2, "user": {"login": "app[bot]", "type": "Bot"},
		"body": "Done", "issue_url": "https://api.github.com/repos/o/r/issues/7"}]`)

	got, err := c.IssueComments(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []IssueComment{
		wantedComment(),
		{ID: 2, Author: Actor{Login: "app[bot]", Type: "Bot"}, Body: "Done", IssueNumber: 7},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("IssueComments() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/issues/7/comments?page=1&per_page=100")
}

func TestIssueCommentsPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, "["+commentAnswer+"]", linkToNext)

	got, err := c.IssueComments(t.Context(), "o", "r", 7, ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}

func TestIssueComment(t *testing.T) {
	c, requests := answering(t, commentAnswer)

	got, err := c.IssueComment(t.Context(), "o", "r", 5000000000)
	if err != nil {
		t.Fatal(err)
	}

	if want := wantedComment(); !reflect.DeepEqual(*got, want) {
		t.Errorf("IssueComment() = %+v, want %+v", *got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/issues/comments/5000000000")
}

func TestACommentThatNamesNoIssueIsAnError(t *testing.T) {
	for _, body := range []string{`{"id": 1}`, `{"id": 1, "issue_url": "https://api.github.com/repos/o/r"}`} {
		c, _ := answering(t, body)

		if got, err := c.IssueComment(t.Context(), "o", "r", 1); got != nil || err == nil {
			t.Errorf("%s: IssueComment() = %+v, %v", body, got, err)
		}
	}
}

func TestIssueEvents(t *testing.T) {
	c, requests := answering(t, `[
		{"id": 1, "event": "labeled", "actor": {"login": "octocat", "type": "User"},
			"label": {"name": "bug", "color": "f29513"}, "created_at": "2026-01-02T03:04:05Z"},
		{"id": 2, "event": "something_new", "actor": null}
	]`)

	got, err := c.IssueEvents(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []IssueEvent{
		{
			ID: 1, Event: "labeled", Actor: Actor{Login: "octocat", Type: "User"},
			Label: Label{Name: "bug", Color: "f29513"}, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		{ID: 2, Event: "something_new"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("IssueEvents() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/issues/7/events?page=1&per_page=100")
}

func TestIssueEventsPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, `[{"id": 1}]`, linkToNext)

	got, err := c.IssueEvents(t.Context(), "o", "r", 7, ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}
