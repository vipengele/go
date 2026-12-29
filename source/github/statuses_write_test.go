package github

import (
	"net/http"
	"testing"
)

func TestCreateCommitStatus(t *testing.T) {
	for want, status := range map[string]NewCommitStatus{
		`{"state":"success","context":"ci","description":"ok","target_url":"t"}`: {State: "success", Context: "ci", Description: "ok", TargetURL: "t"},
		`{"state":"pending"}`: {State: "pending"},
	} {
		c, requests := accepting(t, http.StatusCreated, `{"id": 7, "url": "u", "state": "success"}`)

		got, err := c.CreateCommitStatus(t.Context(), "o", "r", "a/b?c#d", status)
		if err != nil {
			t.Fatal(err)
		}

		if got.ID != 7 || got.URL != "u" || got.State != "success" {
			t.Errorf("CreateCommitStatus() = %+v", got)
		}

		wantRequest(t, requests, "POST /repos/o/r/statuses/a%2Fb%3Fc%23d "+want)
	}
}

func TestACommitStatusOfADotSegmentIsNotSent(t *testing.T) {
	c, requests := accepting(t, http.StatusCreated, `{}`)

	for _, sha := range []string{"", ".", ".."} {
		if _, err := c.CreateCommitStatus(t.Context(), "o", "r", sha, NewCommitStatus{State: "success"}); err == nil {
			t.Errorf("CreateCommitStatus(%q) = nil error", sha)
		}
	}

	if got := requests(); len(got) != 0 {
		t.Errorf("requests = %q, want none", got)
	}
}
