package github

import (
	"context"
	"strconv"
	"time"
)

// A Review is a review of a pull request. SubmittedAt is zero while the review is pending.
type Review struct {
	ID          int64     `json:"id"`
	Author      Actor     `json:"user"`
	Body        string    `json:"body"`
	CommitID    string    `json:"commit_id"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// A ReviewComment is a comment on the diff of a pull request. InReplyToID is zero for a comment that
// replies to none. Line and Position are zero when the comment is outdated, and Line is also zero for
// a comment on a whole file, which SubjectType tells apart.
type ReviewComment struct {
	ID                int64     `json:"id"`
	InReplyToID       int64     `json:"in_reply_to_id"`
	Author            Actor     `json:"user"`
	AuthorAssociation string    `json:"author_association"`
	Body              string    `json:"body"`
	Path              string    `json:"path"`
	Line              int       `json:"line"`
	Position          int       `json:"position"`
	SubjectType       string    `json:"subject_type"`
	URL               string    `json:"html_url"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// Reviews lists the reviews of the pull request of number.
func (r reads) Reviews(ctx context.Context, owner, repo string, number int, opts ListOptions) ([]Review, error) {
	return list[Review](ctx, r.rest, repoPath(owner, repo, "pulls/"+strconv.Itoa(number)+"/reviews"), opts)
}

// ReviewComments lists the review comments of the pull request of number.
func (r reads) ReviewComments(ctx context.Context, owner, repo string, number int, opts ListOptions) ([]ReviewComment, error) {
	return list[ReviewComment](ctx, r.rest, repoPath(owner, repo, "pulls/"+strconv.Itoa(number)+"/comments"), opts)
}
