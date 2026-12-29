package github

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"go.vipengele.org/github/internal/rest"
	"go.vipengele.org/httpclient"
)

// rawAccept asks GitHub for the bytes of a file in place of the JSON that describes it.
const rawAccept = "application/vnd.github.raw+json"

// FileContent reads the file at path, its segments separated by slashes, at the commit, branch or
// tag ref, or on the default branch when ref is empty.
//
// maxBytes is the longest file the call returns and must be positive. A longer file is a
// *httpclient.ResponseTooLargeError, never a cut one. The cap of WithMaxResponseBytes applies too.
//
// A symlink to a file of the repository reads as that file. A directory, a submodule and any other
// symlink are errors. The answer is never cached.
func (r reads) FileContent(ctx context.Context, owner, repo, path, ref string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("github: the size cap of %d bytes is not positive", maxBytes)
	}

	segments := strings.Split(path, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}

	req := rest.Request{
		Method: http.MethodGet,
		Path:   repoPath(owner, repo, "contents/"+strings.Join(segments, "/")),
		Header: http.Header{"Accept": {rawAccept}},
		// The cache keys an entry by URL alone, and what this URL answers depends on Accept. A request
		// that handles a 304 stays out of the cache.
		HandlesNotModified: true,
	}
	if ref != "" {
		req.Query = url.Values{"ref": {ref}}
	}

	resp, err := r.rest.Read(ctx, req)
	if err != nil {
		return nil, err
	}

	// GitHub answers what is not a file with JSON that describes it, whatever Accept asks for, and
	// only the Content-Type tells that from a file that holds JSON.
	contentType := resp.Header.Get("Content-Type")
	// A Content-Type that does not parse leaves mediaType empty, which is refused.
	mediaType, _, _ := mime.ParseMediaType(contentType)
	switch mediaType {
	case rawAccept, "application/vnd.github.raw", "application/vnd.github.v3.raw":
	default:
		return nil, fmt.Errorf("github: get %s: not the content of a file: the answer is %q", req.Path, contentType)
	}

	if int64(len(resp.Body)) > maxBytes {
		return nil, fmt.Errorf("github: get %s: %w", req.Path, &httpclient.ResponseTooLargeError{Limit: maxBytes})
	}

	return resp.Body, nil
}
