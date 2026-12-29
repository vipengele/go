package github

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.vipengele.org/commons/logging"
)

const (
	issueCommentAnswer  = `{"id": 7, "html_url": "u", "issue_url": "https://api.github.com/repos/o/r/issues/3"}`
	reviewCommentAnswer = `{"id": 7, "html_url": "u"}`
)

// accepting returns a Client of a server that answers every request with status and body, and a
// function that returns the requests the server got, each as its method, its escaped path with the
// query and the body sent.
func accepting(t *testing.T, status int, body string) (*Client, func() []string) {
	t.Helper()

	var (
		mu       sync.Mutex
		requests []string
	)

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}

		mu.Lock()
		defer mu.Unlock()

		requests = append(requests, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(sent)))

		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)

	c, err := NewClient("tool", Token(""), WithAPIURL(s.URL), WithLogger(logging.Discard()))
	if err != nil {
		t.Fatal(err)
	}

	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(requests)
	}
}

func TestCreateIssueComment(t *testing.T) {
	c, requests := accepting(t, http.StatusCreated, issueCommentAnswer)

	got, err := c.CreateIssueComment(t.Context(), "a/b", "c?d", 3, "hello")
	if err != nil {
		t.Fatal(err)
	}

	if got.ID != 7 || got.URL != "u" || got.IssueNumber != 3 {
		t.Errorf("CreateIssueComment() = %+v", got)
	}

	wantRequest(t, requests, `POST /repos/a%2Fb/c%3Fd/issues/3/comments {"body":"hello"}`)
}

func TestUpdateIssueComment(t *testing.T) {
	c, requests := accepting(t, http.StatusOK, issueCommentAnswer)

	got, err := c.UpdateIssueComment(t.Context(), "o", "r", 7, "edited")
	if err != nil {
		t.Fatal(err)
	}

	if got.ID != 7 || got.URL != "u" {
		t.Errorf("UpdateIssueComment() = %+v", got)
	}

	wantRequest(t, requests, `PATCH /repos/o/r/issues/comments/7 {"body":"edited"}`)
}

func TestCreateFileComment(t *testing.T) {
	c, requests := accepting(t, http.StatusCreated, reviewCommentAnswer)

	got, err := c.CreateFileComment(t.Context(), "o", "r", 3, NewFileComment{CommitID: "abc", Path: "a.go", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}

	if got.ID != 7 || got.URL != "u" {
		t.Errorf("CreateFileComment() = %+v", got)
	}

	wantRequest(t, requests,
		`POST /repos/o/r/pulls/3/comments {"commit_id":"abc","path":"a.go","body":"b","subject_type":"file"}`)
}

func TestAFileCommentWithoutACommitIsNotSent(t *testing.T) {
	c, requests := accepting(t, http.StatusCreated, reviewCommentAnswer)

	if _, err := c.CreateFileComment(t.Context(), "o", "r", 3, NewFileComment{Path: "a.go", Body: "b"}); err == nil {
		t.Error("CreateFileComment() sent a comment without a commit")
	}

	if got := requests(); len(got) != 0 {
		t.Errorf("requests = %q, want none", got)
	}
}

func TestReplyToReviewComment(t *testing.T) {
	c, requests := accepting(t, http.StatusCreated, reviewCommentAnswer)

	got, err := c.ReplyToReviewComment(t.Context(), "o", "r", 3, 5, "yes")
	if err != nil {
		t.Fatal(err)
	}

	if got.ID != 7 || got.URL != "u" {
		t.Errorf("ReplyToReviewComment() = %+v", got)
	}

	wantRequest(t, requests, `POST /repos/o/r/pulls/3/comments/5/replies {"body":"yes"}`)
}

func TestDeleteReviewComment(t *testing.T) {
	c, requests := accepting(t, http.StatusNoContent, "")

	if err := c.DeleteReviewComment(t.Context(), "o", "r", 5); err != nil {
		t.Fatal(err)
	}

	wantRequest(t, requests, "DELETE /repos/o/r/pulls/comments/5")
}

func TestDeletingAReviewCommentThatIsNotThereIsNotFound(t *testing.T) {
	c, _ := accepting(t, http.StatusNotFound, `{"message": "Not Found"}`)

	if err := c.DeleteReviewComment(t.Context(), "o", "r", 5); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteReviewComment() error = %v, want ErrNotFound", err)
	}
}

func TestAWriteWhoseAnswerIsNullOrNotJSONIsAnError(t *testing.T) {
	for _, body := range []string{`null`, `[`} {
		c, _ := accepting(t, http.StatusCreated, body)

		got, err := c.CreateIssueComment(t.Context(), "o", "r", 3, "hello")
		if got != nil || err == nil || !strings.Contains(err.Error(), "/repos/o/r/issues/3/comments") {
			t.Errorf("%s: CreateIssueComment() = %v, %v", body, got, err)
		}
	}
}
