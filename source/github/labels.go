package github

import "context"

// A Label is a label of a repository. Color is six hexadecimal digits without a leading #.
type Label struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

// Labels lists the labels of the repository.
func (r reads) Labels(ctx context.Context, owner, repo string, opts ListOptions) ([]Label, error) {
	return list[Label](ctx, r.rest, repoPath(owner, repo, "labels"), opts)
}
