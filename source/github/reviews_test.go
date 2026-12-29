package github

import (
	"reflect"
	"testing"
	"time"
)

func TestReviews(t *testing.T) {
	c, requests := answering(t, `[
		{"id": 80, "user": {"login": "app[bot]", "type": "Bot"}, "body": "Ship it", "commit_id": "aaa",
			"state": "APPROVED", "submitted_at": "2026-01-02T03:04:05Z"},
		{"id": 81, "user": null, "body": null, "commit_id": null, "state": "PENDING"}
	]`)

	got, err := c.Reviews(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []Review{
		{
			ID: 80, Author: Actor{Login: "app[bot]", Type: "Bot"}, Body: "Ship it", CommitID: "aaa",
			State: "APPROVED", SubmittedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		{ID: 81, State: "PENDING"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Reviews() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/pulls/7/reviews?page=1&per_page=100")
}

func TestReviewsPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, `[{"id": 80}]`, linkToNext)

	got, err := c.Reviews(t.Context(), "o", "r", 7, ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}

func TestReviewComments(t *testing.T) {
	c, requests := answering(t, `[
		{"id": 10, "user": {"login": "octocat", "type": "User"}, "author_association": "MEMBER",
			"body": "Why?", "path": "a.go", "line": 4, "position": 2, "subject_type": "line",
			"html_url": "https://github.com/o/r/pull/7#discussion_r10",
			"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-03T03:04:05Z"},
		{"id": 11, "in_reply_to_id": 10, "user": null, "author_association": "NONE", "body": "Because",
			"path": "a.go", "line": null, "position": null}
	]`)

	got, err := c.ReviewComments(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []ReviewComment{
		{
			ID: 10, Author: Actor{Login: "octocat", Type: "User"}, AuthorAssociation: "MEMBER", Body: "Why?",
			Path: "a.go", Line: 4, Position: 2, SubjectType: "line",
			URL:       "https://github.com/o/r/pull/7#discussion_r10",
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			UpdatedAt: time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC),
		},
		{ID: 11, InReplyToID: 10, AuthorAssociation: "NONE", Body: "Because", Path: "a.go"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReviewComments() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/pulls/7/comments?page=1&per_page=100")
}

func TestReviewCommentsPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, `[{"id": 10}]`, linkToNext)

	got, err := c.ReviewComments(t.Context(), "o", "r", 7, ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}
