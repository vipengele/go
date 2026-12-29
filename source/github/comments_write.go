package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"go.vipengele.org/github/internal/rest"
)

// A NewFileComment is a comment to make on a whole file of a pull request. CommitID is the commit of
// the pull request the comment is about, and is required.
type NewFileComment struct {
	CommitID string `json:"commit_id"`
	Path     string `json:"path"`
	Body     string `json:"body"`
}

// CreateIssueComment comments on the conversation of the issue or pull request of number.
func (w writes) CreateIssueComment(ctx context.Context, owner, repo string, number int, body string) (*IssueComment, error) {
	return send[IssueComment](ctx, w.rest, http.MethodPost, issuePath(owner, repo, number, "/comments"), textBody{body})
}

// UpdateIssueComment replaces the body of the comment of id, which is the id of a comment and not the
// number of an issue.
func (w writes) UpdateIssueComment(ctx context.Context, owner, repo string, id int64, body string) (*IssueComment, error) {
	path := repoPath(owner, repo, "issues/comments/"+strconv.FormatInt(id, 10))

	return send[IssueComment](ctx, w.rest, http.MethodPatch, path, textBody{body})
}

// CreateFileComment comments on a whole file of the pull request of number. A review cannot hold such
// a comment, so each one is a request of its own. An empty CommitID is an error, and nothing is sent.
func (w writes) CreateFileComment(ctx context.Context, owner, repo string, number int, comment NewFileComment) (*ReviewComment, error) {
	if comment.CommitID == "" {
		return nil, errors.New("github: the comment has no commit")
	}

	path := repoPath(owner, repo, "pulls/"+strconv.Itoa(number)+"/comments")

	return send[ReviewComment](ctx, w.rest, http.MethodPost, path, struct {
		NewFileComment
		SubjectType string `json:"subject_type"`
	}{comment, "file"})
}

// ReplyToReviewComment replies to the review comment of id on the pull request of number.
func (w writes) ReplyToReviewComment(ctx context.Context, owner, repo string, number int, id int64, body string) (*ReviewComment, error) {
	path := repoPath(owner, repo, "pulls/"+strconv.Itoa(number)+"/comments/"+strconv.FormatInt(id, 10)+"/replies")

	return send[ReviewComment](ctx, w.rest, http.MethodPost, path, textBody{body})
}

// DeleteReviewComment deletes the review comment of id. The error matches ErrNotFound when there is
// none, and also when the comment cannot be seen.
func (w writes) DeleteReviewComment(ctx context.Context, owner, repo string, id int64) error {
	path := repoPath(owner, repo, "pulls/comments/"+strconv.FormatInt(id, 10))

	_, err := w.rest.Write(ctx, rest.Request{Method: http.MethodDelete, Path: path})

	return err
}

// textBody is the request of a write that carries only a text.
type textBody struct {
	Body string `json:"body"`
}

// send writes body to path and reads the object GitHub answers with. An error in reading the answer
// does not undo the write.
func send[T any](ctx context.Context, c *rest.Client, method, path string, body any) (*T, error) {
	resp, err := c.Write(ctx, rest.Request{Method: method, Path: path, Body: body})
	if err != nil {
		return nil, err
	}

	var v *T
	if err := json.Unmarshal(resp.Body, &v); err != nil {
		return nil, fmt.Errorf("github: %s %s: %w", method, path, err)
	}

	if v == nil {
		return nil, fmt.Errorf("github: %s %s: the answer is null", method, path)
	}

	return v, nil
}
