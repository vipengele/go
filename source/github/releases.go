package github

import (
	"context"
	"iter"
	"net/http"
	"net/url"
	"time"

	"go.vipengele.org/github/internal/rest"
)

// A Release is a release of a repository. PublishedAt is zero for a draft.
type Release struct {
	ID          int64     `json:"id"`
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	CreatedAt   time.Time `json:"created_at"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []Asset   `json:"assets"`
}

// An Asset is a file attached to a Release.
type Asset struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"browser_download_url"`
}

// LatestRelease returns the release GitHub names the latest of owner/repo, which is neither a draft
// nor a prerelease. A repository with no such release is ErrNotFound.
func (r reads) LatestRelease(ctx context.Context, owner, repo string) (*Release, error) {
	return get[Release](ctx, r.rest, repoPath(owner, repo, "releases/latest"))
}

// ReleaseByTag returns the release of the tag of owner/repo. A tag with no published release is
// ErrNotFound.
func (r reads) ReleaseByTag(ctx context.Context, owner, repo, tag string) (*Release, error) {
	return get[Release](ctx, r.rest, repoPath(owner, repo, "releases/tags/"+url.PathEscape(tag)))
}

// Releases returns every release of owner/repo.
func (r reads) Releases(ctx context.Context, owner, repo string, opts ListOptions) ([]Release, error) {
	return list[Release](ctx, r.rest, repoPath(owner, repo, "releases"), opts)
}

// ReleasePages is Releases one page at a time: the request of a page is sent only when the caller
// asks for it, so breaking out of the loop reads no further. It yields an error once, with no
// releases, and ends. More to read after the MaxPages pages of opts is a *PageLimitError.
func (r reads) ReleasePages(ctx context.Context, owner, repo string, opts ListOptions) iter.Seq2[[]Release, error] {
	return rest.Pages[Release](ctx, r.rest, rest.Request{Method: http.MethodGet, Path: repoPath(owner, repo, "releases")}, opts)
}
