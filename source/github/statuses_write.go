package github

import (
	"context"
	"net/http"
)

// A NewCommitStatus is a status to set on a commit. State is error, failure, pending or success. An
// empty Context is left to GitHub, which takes "default".
type NewCommitStatus struct {
	State       string `json:"state"`
	Context     string `json:"context,omitempty"`
	Description string `json:"description,omitempty"`
	TargetURL   string `json:"target_url,omitempty"`
}

// A CreatedStatus is a status as GitHub answers its creation, with its id and its API URL.
type CreatedStatus struct {
	CommitStatus
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

// CreateCommitStatus sets a status on the commit of sha.
func (w writes) CreateCommitStatus(ctx context.Context, owner, repo, sha string, status NewCommitStatus) (*CreatedStatus, error) {
	segment, err := pathSegment("commit SHA", sha)
	if err != nil {
		return nil, err
	}

	return send[CreatedStatus](ctx, w.rest, http.MethodPost, repoPath(owner, repo, "statuses/"+segment), status)
}
