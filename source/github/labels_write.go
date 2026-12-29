package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"go.vipengele.org/github/internal/rest"
)

// A NewLabel is a label to create in a repository. Color is six hexadecimal digits without a leading
// #, and an empty one is left to GitHub.
type NewLabel struct {
	Name        string `json:"name"`
	Color       string `json:"color,omitempty"`
	Description string `json:"description,omitempty"`
}

// A LabelUpdate is the change of a label. An empty field is left as it is, so a description cannot be
// cleared.
type LabelUpdate struct {
	NewName     string `json:"new_name,omitempty"`
	Color       string `json:"color,omitempty"`
	Description string `json:"description,omitempty"`
}

// A RepoLabel is a label as GitHub answers a write, with its id and its API URL.
type RepoLabel struct {
	Label
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

// CreateLabel creates a label in the repository.
func (w writes) CreateLabel(ctx context.Context, owner, repo string, label NewLabel) (*RepoLabel, error) {
	return send[RepoLabel](ctx, w.rest, http.MethodPost, repoPath(owner, repo, "labels"), label)
}

// UpdateLabel changes the label of name.
func (w writes) UpdateLabel(ctx context.Context, owner, repo, name string, update LabelUpdate) (*RepoLabel, error) {
	segment, err := pathSegment("label name", name)
	if err != nil {
		return nil, err
	}

	return send[RepoLabel](ctx, w.rest, http.MethodPatch, repoPath(owner, repo, "labels/"+segment), update)
}

// DeleteLabel deletes the label of name from the repository. The error matches ErrNotFound when there
// is none, and also when the repository cannot be seen.
func (w writes) DeleteLabel(ctx context.Context, owner, repo, name string) error {
	segment, err := pathSegment("label name", name)
	if err != nil {
		return err
	}

	_, err = w.rest.Write(ctx, rest.Request{Method: http.MethodDelete, Path: repoPath(owner, repo, "labels/"+segment)})

	return err
}

// AddLabels adds labels to the issue or pull request of number, and returns every label it then has.
// An empty list is an error and nothing is sent: GitHub reads it as removing every label.
func (w writes) AddLabels(ctx context.Context, owner, repo string, number int, labels []string) ([]RepoLabel, error) {
	if len(labels) == 0 {
		return nil, errors.New("github: no label to add")
	}

	path := repoPath(owner, repo, "issues/"+strconv.Itoa(number)+"/labels")

	all, err := send[[]RepoLabel](ctx, w.rest, http.MethodPost, path, struct {
		Labels []string `json:"labels"`
	}{labels})
	if err != nil {
		return nil, err
	}

	return *all, nil
}

// RemoveLabel removes the label of name from the issue or pull request of number. The error matches
// ErrNotFound when the issue does not have the label, and also when the issue cannot be seen.
func (w writes) RemoveLabel(ctx context.Context, owner, repo string, number int, name string) error {
	segment, err := pathSegment("label name", name)
	if err != nil {
		return err
	}

	_, err = w.rest.Write(ctx, rest.Request{Method: http.MethodDelete, Path: issuePath(owner, repo, number, "/labels/"+segment)})

	return err
}

// pathSegment escapes value, which what names, as one segment of a path. It refuses an empty value and
// a dot segment, which escaping leaves as they are and a server or proxy can resolve to the path of
// another endpoint.
func pathSegment(what, value string) (string, error) {
	if value == "" || value == "." || value == ".." {
		return "", fmt.Errorf("github: the %s %q is not a segment of a path", what, value)
	}

	return url.PathEscape(value), nil
}
