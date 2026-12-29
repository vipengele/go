package github

import (
	"context"
	"net/url"
)

// A Permission is what an account may do in a repository, both fields as GitHub gives them.
// Permission is one of admin, write, read and none, with maintain answered as write and triage as
// read; RoleName names the role, a custom one included.
type Permission struct {
	Permission string `json:"permission"`
	RoleName   string `json:"role_name"`
}

// Permission reads the permission of the account login in the repository.
func (r reads) Permission(ctx context.Context, owner, repo, login string) (*Permission, error) {
	return get[Permission](ctx, r.rest, repoPath(owner, repo, "collaborators/"+url.PathEscape(login)+"/permission"))
}
