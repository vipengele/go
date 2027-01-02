package github

import "context"

// An InstallationRepository is a repository an App installation can access. URL is its web page.
type InstallationRepository struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
	URL           string `json:"html_url"`
}

// InstallationRepositories lists the repositories of the installation the client is authenticated as,
// archived ones included. GitHub answers it to an installation token alone. A cache is per
// credential: the URL is the same for every installation, so a shared one holds the repositories of
// another.
func (r reads) InstallationRepositories(ctx context.Context, opts ListOptions) ([]InstallationRepository, error) {
	return listWrapped[InstallationRepository](ctx, r.rest, "/installation/repositories", "repositories", opts)
}
