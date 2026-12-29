package github

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"go.vipengele.org/github/internal/rest"
)

// A CommitStatus is one status set on a commit. Description and TargetURL are empty when the status
// was set without them.
type CommitStatus struct {
	Context     string    `json:"context"`
	State       string    `json:"state"`
	Description string    `json:"description"`
	TargetURL   string    `json:"target_url"`
	CreatedAt   time.Time `json:"created_at"`
}

// A CombinedStatus is the overall state of a commit and the latest status of each of its contexts.
type CombinedStatus struct {
	State    string
	Statuses []CommitStatus
}

// CombinedStatus reads the combined status of the commit sha names. opts bounds the pages of its
// statuses, and a State that differs between two of them is an *IncompleteListError.
func (r reads) CombinedStatus(ctx context.Context, owner, repo, sha string, opts ListOptions) (*CombinedStatus, error) {
	path := repoPath(owner, repo, "commits/"+url.PathEscape(sha)+"/status")

	statuses, state, err := rest.ListWrappedWith[CommitStatus](ctx, r.rest,
		rest.Request{Method: http.MethodGet, Path: path}, "statuses", "state", opts)
	if err != nil {
		return nil, err
	}

	return &CombinedStatus{State: state, Statuses: statuses}, nil
}

// CommitStatuses lists every status set on the commit sha names, newest first as GitHub gives them,
// so a context set several times is listed several times.
func (r reads) CommitStatuses(ctx context.Context, owner, repo, sha string, opts ListOptions) ([]CommitStatus, error) {
	return list[CommitStatus](ctx, r.rest, repoPath(owner, repo, "commits/"+url.PathEscape(sha)+"/statuses"), opts)
}
