package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"go.vipengele.org/github"
	"go.vipengele.org/github/internal/rest"
	"go.vipengele.org/httpclient"
)

// ErrNotInstalled matches the error for a repository the App is not installed on. GitHub answers the
// same for a repository that does not exist. The error wraps the *github.StatusError.
var ErrNotInstalled = errors.New("github: the App is not installed on the repository")

// An Installation is the installation of an App on a repository. It is safe for concurrent use.
//
// Formatting or marshalling an Installation writes a placeholder in its place.
type Installation struct {
	placeholder

	app *App
	// lookup is the path that answers with the installation of the repository.
	lookup string
	// id is the installation's id, 0 while it is not known. A copy of the Installation shares it.
	id     *atomic.Int64
	narrow narrowing
}

// narrowing is the body of the request for a token. GitHub reads a field left out as everything the
// installation has.
type narrowing struct {
	Repositories []string          `json:"repositories,omitempty"`
	Permissions  map[string]string `json:"permissions,omitempty"`
}

// An InstallationOption narrows the token of an Installation.
type InstallationOption func(*narrowing) error

// WithRepositories narrows the token to the repositories names, each without its owner. No name at
// all, or an empty one, is a *httpclient.ConfigError from Installation, so that a list computed
// empty never becomes a token for every repository.
func WithRepositories(names ...string) InstallationOption {
	names = slices.Clone(names)

	return func(n *narrowing) error {
		if len(names) == 0 {
			return refused("Repositories", "names no repository")
		}

		if slices.Contains(names, "") {
			return refused("Repositories", "holds an empty name")
		}

		n.Repositories = names

		return nil
	}
}

// WithPermissions narrows the token to permissions, the access by the name of the permission, such
// as "contents": "read". An empty map, or an empty name or access in it, is a
// *httpclient.ConfigError from Installation, so that it never becomes a token with every permission.
func WithPermissions(permissions map[string]string) InstallationOption {
	permissions = maps.Clone(permissions)

	return func(n *narrowing) error {
		if len(permissions) == 0 {
			return refused("Permissions", "names no permission")
		}

		for name, access := range permissions {
			if name == "" || access == "" {
				return refused("Permissions", "holds an empty name or access")
			}
		}

		n.Permissions = permissions

		return nil
	}
}

// Installation returns the installation of a on the repository owner/repo. It sends no request.
// Without an option the token reaches every repository and has every permission of the installation.
func (a *App) Installation(owner, repo string, opts ...InstallationOption) (*Installation, error) {
	if !isSegment(owner) {
		return nil, refused("Owner", "is not the name of an account")
	}

	if !isSegment(repo) {
		return nil, refused("Repo", "is not the name of a repository")
	}

	i := &Installation{
		app:    a,
		lookup: "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/installation",
		id:     &atomic.Int64{},
	}

	for _, opt := range opts {
		if err := opt(&i.narrow); err != nil {
			return nil, err
		}
	}

	return i, nil
}

// isSegment reports whether name, once escaped, is one segment of a path. A server or proxy can
// resolve a dot segment, or a slash that is escaped, to the path of another endpoint.
func isSegment(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

// exchange returns a new installation token. Its errors quote no token.
func (i *Installation) exchange(ctx context.Context) (httpclient.Token, error) {
	id, err := i.installationID(ctx)
	if err != nil {
		return httpclient.Token{}, err
	}

	req := rest.Request{Method: http.MethodPost, Path: fmt.Sprintf("/app/installations/%d/access_tokens", id)}
	if i.narrow.Repositories != nil || i.narrow.Permissions != nil {
		req.Body = i.narrow
	}

	// A token whose answer is lost is unused until it expires, so the request is sent again like a read.
	resp, err := i.app.exchanges.Read(ctx, req)
	if err != nil {
		if errors.Is(err, github.ErrNotFound) {
			// An App that is uninstalled and installed again has another id, which the next exchange
			// looks up.
			i.id.CompareAndSwap(id, 0)
		}

		return httpclient.Token{}, err
	}

	var answer struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}

	// The error of Unmarshal can quote the answer. A token with no expiry would never be replaced.
	if json.Unmarshal(resp.Body, &answer) != nil || answer.Token == "" || answer.ExpiresAt.IsZero() {
		return httpclient.Token{}, fmt.Errorf("github: POST %s: the answer holds no token with an expiry", req.Path)
	}

	return httpclient.Token{AccessToken: answer.Token, Expiry: answer.ExpiresAt}, nil
}

// installationID returns the id of the installation, looked up until an answer names it.
func (i *Installation) installationID(ctx context.Context) (int64, error) {
	if id := i.id.Load(); id != 0 {
		return id, nil
	}

	resp, err := i.app.exchanges.Read(ctx, rest.Request{Method: http.MethodGet, Path: i.lookup})
	if errors.Is(err, github.ErrNotFound) {
		return 0, fmt.Errorf("%w: %w", ErrNotInstalled, err)
	}

	if err != nil {
		return 0, err
	}

	var answer struct {
		ID int64 `json:"id"`
	}

	if json.Unmarshal(resp.Body, &answer) != nil || answer.ID <= 0 {
		return 0, fmt.Errorf("github: GET %s: the answer holds no installation id", i.lookup)
	}

	i.id.Store(answer.ID)

	return answer.ID, nil
}
