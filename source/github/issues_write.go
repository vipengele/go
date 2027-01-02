package github

import (
	"context"
	"net/http"
)

// An IssueUpdate is the change of an issue. A nil field is left as it is, and a pointer to "" clears
// a body. State is open or closed, and StateReason says why the state is what it is.
type IssueUpdate struct {
	Title       *string `json:"title,omitempty"`
	Body        *string `json:"body,omitempty"`
	State       *string `json:"state,omitempty"`
	StateReason *string `json:"state_reason,omitempty"`
}

// UpdateIssue changes the issue or pull request of number.
func (w writes) UpdateIssue(ctx context.Context, owner, repo string, number int, update IssueUpdate) (*Issue, error) {
	return send[Issue](ctx, w.rest, http.MethodPatch, issuePath(owner, repo, number, ""), update)
}
