package github

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// LatestReleaseTag returns the tag of the latest release of owner/repo and the URL of its page, read
// from the redirect of the web page releases/latest below the URL of WithWebURL. The page URL is on
// the origin of that URL. It does not use the API and so spends none of its rate limit quota. Neither the client's credential nor the Jar of a
// client of WithHTTPClient is used, so the page of a private repository names no release. The
// Transport of that client must add no credential. The request is sent once and not cached. A client
// with a WithAPIURL other than the default and no WithWebURL gets an error, and nothing is sent.
//
// Any answer other than a redirect to a release tag page of owner/repo, their names compared without
// regard to case, is an *UnexpectedRedirectError, among them a repository with no release, a renamed
// repository and a rate limit. LatestRelease asks the API instead, when the caller chooses to. A
// redirect whose Location does not parse fails as a request that got no answer does: [http.Client]
// itself fails it, before CheckRedirect is consulted.
func (r reads) LatestReleaseTag(ctx context.Context, owner, repo string) (tag, pageURL string, err error) {
	path := "/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/releases/latest"

	resp, err := r.rest.Page(ctx, path)
	if err != nil {
		return "", "", err
	}

	unexpected := &UnexpectedRedirectError{Path: path, StatusCode: resp.StatusCode}

	// Location fails for an answer with no Location or with one that does not parse.
	location, err := resp.Location()
	if err != nil {
		return "", "", unexpected
	}

	tag = tagOfRedirect(resp.StatusCode, resp.Request.URL, location)
	if tag == "" {
		unexpected.Location = location.String()

		return "", "", unexpected
	}

	// Only the path of the Location is matched, so its origin is not the one the page is on.
	page := &url.URL{Scheme: resp.Request.URL.Scheme, Host: resp.Request.URL.Host, Path: location.Path, RawPath: location.RawPath}

	return tag, page.String(), nil
}

// tagOfRedirect returns the tag an answer of status to the page requested names, or "" when it names
// none. The path of location is that of requested with /latest replaced by /tag/<tag>. GitHub corrects
// the case of a name, so the part before the tag is compared without regard to it.
func tagOfRedirect(status int, requested, location *url.URL) string {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return ""
	}

	prefix := strings.TrimSuffix(requested.Path, "latest") + "tag/"

	// A path no longer than prefix leaves nothing after the cut and so names no tag.
	cut := min(len(prefix), len(location.Path))
	if !strings.EqualFold(location.Path[:cut], prefix) {
		return ""
	}

	return location.Path[cut:]
}
