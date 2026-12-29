package github

import (
	"context"
	"encoding/json"
	"fmt"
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
	return r.release(ctx, releasesPath(owner, repo)+"/latest")
}

// ReleaseByTag returns the release of the tag of owner/repo. A tag with no published release is
// ErrNotFound.
func (r reads) ReleaseByTag(ctx context.Context, owner, repo, tag string) (*Release, error) {
	return r.release(ctx, releasesPath(owner, repo)+"/tags/"+url.PathEscape(tag))
}

// Releases returns every release of owner/repo.
func (r reads) Releases(ctx context.Context, owner, repo string, opts ListOptions) ([]Release, error) {
	return rest.List[Release](ctx, r.rest, rest.Request{Method: http.MethodGet, Path: releasesPath(owner, repo)}, opts)
}

// ReleasePages is Releases one page at a time: the request of a page is sent only when the caller
// asks for it, so breaking out of the loop reads no further. It yields an error once, with no
// releases, and ends. More to read after the MaxPages pages of opts is a *PageLimitError.
func (r reads) ReleasePages(ctx context.Context, owner, repo string, opts ListOptions) iter.Seq2[[]Release, error] {
	return rest.Pages[Release](ctx, r.rest, rest.Request{Method: http.MethodGet, Path: releasesPath(owner, repo)}, opts)
}

func (r reads) release(ctx context.Context, path string) (*Release, error) {
	resp, err := r.rest.Read(ctx, rest.Request{Method: http.MethodGet, Path: path})
	if err != nil {
		return nil, err
	}

	// Decoding into a pointer tells a null body, which leaves it nil, from a release.
	var release *Release
	if err := json.Unmarshal(resp.Body, &release); err != nil {
		return nil, fmt.Errorf("github: GET %s: %w", path, err)
	}

	if release == nil {
		return nil, fmt.Errorf("github: GET %s: the answer is null", path)
	}

	return release, nil
}

func releasesPath(owner, repo string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/releases"
}
