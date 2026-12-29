package github

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

// A NewReview is a review to submit on a pull request. Event is COMMENT, APPROVE or REQUEST_CHANGES.
// CommitID is the commit reviewed, and an empty one is left to GitHub, which takes the latest.
type NewReview struct {
	Event    string             `json:"event"`
	CommitID string             `json:"commit_id,omitempty"`
	Body     string             `json:"body,omitempty"`
	Comments []NewReviewComment `json:"comments"`
}

// A NewReviewComment is a comment of a NewReview on a line of the diff, or on the lines from StartLine
// to Line. Side and StartSide are LEFT, the base, or RIGHT, the head.
type NewReviewComment struct {
	Path      string `json:"path"`
	Body      string `json:"body"`
	Line      int    `json:"line"`
	Side      string `json:"side,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	StartSide string `json:"start_side,omitempty"`
}

// A CreatedReview is a review as GitHub answers its creation, with the address of its page.
type CreatedReview struct {
	Review
	URL string `json:"html_url"`
}

// CreateReview submits a review of the pull request of number. An empty Event is an error: GitHub
// keeps a review without one pending, visible to nobody else. The review and its comments are made
// together or not at all: one comment GitHub cannot place fails the call with a *StatusError of status
// 422.
func (w writes) CreateReview(ctx context.Context, owner, repo string, number int, review NewReview) (*CreatedReview, error) {
	if review.Event == "" {
		return nil, errors.New("github: the review has no event")
	}

	if review.Comments == nil {
		review.Comments = []NewReviewComment{}
	}

	path := repoPath(owner, repo, "pulls/"+strconv.Itoa(number)+"/reviews")

	return send[CreatedReview](ctx, w.rest, http.MethodPost, path, review)
}
