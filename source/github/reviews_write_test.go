package github

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestCreateReview(t *testing.T) {
	for want, review := range map[string]NewReview{
		`{"event":"APPROVE","comments":[]}`: {Event: "APPROVE"},
		`{"event":"REQUEST_CHANGES","commit_id":"abc","body":"see below","comments":[` +
			`{"path":"a.go","body":"one","line":4},` +
			`{"path":"a.go","body":"range","line":9,"side":"RIGHT","start_line":7,"start_side":"LEFT"}]}`: {
			Event: "REQUEST_CHANGES", CommitID: "abc", Body: "see below",
			Comments: []NewReviewComment{
				{Path: "a.go", Body: "one", Line: 4},
				{Path: "a.go", Body: "range", Line: 9, Side: "RIGHT", StartLine: 7, StartSide: "LEFT"},
			},
		},
	} {
		c, requests := accepting(t, http.StatusOK, `{"id": 8, "html_url": "u", "state": "APPROVED"}`)

		got, err := c.CreateReview(t.Context(), "o", "r", 3, review)
		if err != nil {
			t.Fatal(err)
		}

		if got.ID != 8 || got.URL != "u" || got.State != "APPROVED" {
			t.Errorf("CreateReview() = %+v", got)
		}

		wantRequest(t, requests, "POST /repos/o/r/pulls/3/reviews "+want)
	}
}

func TestAReviewWithACommentGitHubCannotPlaceFailsWholeWithItsDetail(t *testing.T) {
	c, requests := accepting(t, http.StatusUnprocessableEntity,
		`{"message": "Unprocessable Entity", "errors": ["Line could not be resolved"]}`)

	got, err := c.CreateReview(t.Context(), "o", "r", 3, NewReview{
		Event:    "COMMENT",
		Comments: []NewReviewComment{{Path: "a.go", Body: "b", Line: 99}},
	})

	var status *StatusError
	if got != nil || !errors.As(err, &status) || status.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(err.Error(), "Line could not be resolved") {
		t.Errorf("CreateReview() = %v, %v", got, err)
	}

	wantRequest(t, requests,
		`POST /repos/o/r/pulls/3/reviews {"event":"COMMENT","comments":[{"path":"a.go","body":"b","line":99}]}`)
}

func TestAReviewWithoutAnEventIsNotSent(t *testing.T) {
	c, requests := accepting(t, http.StatusOK, `{"id": 8}`)

	if _, err := c.CreateReview(t.Context(), "o", "r", 3, NewReview{Body: "b"}); err == nil {
		t.Error("CreateReview() sent a review without an event")
	}

	if got := requests(); len(got) != 0 {
		t.Errorf("requests = %q, want none", got)
	}
}
