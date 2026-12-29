package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"go.vipengele.org/github/internal/rest"
)

// repoPath returns the path of a repository with suffix, which is already escaped, below it.
func repoPath(owner, repo, suffix string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/" + suffix
}

// get reads the one object at path. An answer of null is an error, not an empty object.
func get[T any](ctx context.Context, c *rest.Client, path string) (*T, error) {
	resp, err := c.Read(ctx, rest.Request{Method: http.MethodGet, Path: path})
	if err != nil {
		return nil, err
	}

	var v *T
	if err := json.Unmarshal(resp.Body, &v); err != nil {
		return nil, fmt.Errorf("github: get %s: %w", path, err)
	}

	if v == nil {
		return nil, fmt.Errorf("github: get %s: the answer is null", path)
	}

	return v, nil
}

// list reads every page of the list at path.
func list[T any](ctx context.Context, c *rest.Client, path string, opts ListOptions) ([]T, error) {
	return rest.List[T](ctx, c, rest.Request{Method: http.MethodGet, Path: path}, opts)
}

// listWrapped is list for a list GitHub answers as an object holding the items under key.
func listWrapped[T any](ctx context.Context, c *rest.Client, path, key string, opts ListOptions) ([]T, error) {
	return rest.ListWrapped[T](ctx, c, rest.Request{Method: http.MethodGet, Path: path}, key, opts)
}
