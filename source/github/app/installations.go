package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.vipengele.org/github"
	"go.vipengele.org/github/internal/rest"
)

// An InstallationInfo is what GitHub answers about an installation of an App.
type InstallationInfo struct {
	ID int64 `json:"id"`
	// Account is the account the App is installed on. GitHub names an enterprise by a slug, so its
	// Login and Type are empty.
	Account github.Actor `json:"account"`
	// SuspendedAt is when the installation was suspended, zero when it is not.
	SuspendedAt time.Time `json:"suspended_at"`
}

// UnmarshalJSON decodes an installation as the REST API answers it. One without an id is an error.
func (i *InstallationInfo) UnmarshalJSON(data []byte) error {
	type fields InstallationInfo
	if err := json.Unmarshal(data, (*fields)(i)); err != nil {
		return err
	}

	if i.ID <= 0 {
		return errors.New("the answer holds no installation id")
	}

	return nil
}

// Installations returns every installation of a, the suspended ones included.
func (a *App) Installations(ctx context.Context, opts github.ListOptions) ([]InstallationInfo, error) {
	return rest.List[InstallationInfo](ctx, a.rest, rest.Request{Method: http.MethodGet, Path: "/app/installations"}, opts)
}

// RepositoryInstallation returns the installation of a on the repository owner/repo, which can be a
// suspended one. A repository without the App is ErrNotInstalled.
func (a *App) RepositoryInstallation(ctx context.Context, owner, repo string) (*InstallationInfo, error) {
	path, err := installationPath(owner, repo)
	if err != nil {
		return nil, err
	}

	return readInstallation(ctx, a.rest, path)
}

// readInstallation reads the installation of the repository whose path is path through c.
func readInstallation(ctx context.Context, c *rest.Client, path string) (*InstallationInfo, error) {
	resp, err := c.Read(ctx, rest.Request{Method: http.MethodGet, Path: path})
	if err != nil {
		return nil, notInstalled(err)
	}

	info := &InstallationInfo{}
	if err := json.Unmarshal(resp.Body, info); err != nil {
		return nil, fmt.Errorf("github: GET %s: %w", path, err)
	}

	return info, nil
}
