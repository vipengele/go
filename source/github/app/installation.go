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
	"sync"
	"time"

	"go.vipengele.org/github"
	"go.vipengele.org/github/internal/rest"
	"go.vipengele.org/httpclient"
)

// ErrNotInstalled matches the error for a repository the App is not installed on, and for an ID that
// is not that of an installation of the App. GitHub answers the same for a repository that does not
// exist. The error wraps the *github.StatusError.
var ErrNotInstalled = errors.New("github: the App is not installed")

const (
	// renewalMargin is how long before its expiry the renewal of a token starts. Every attempt of a call
	// carries the token the call started with, so the margin is longer than the waits of a call under the
	// default rate-limit ceiling. A call that waits longer, or that starts later in the margin with the
	// token still held, can meet a 401.
	renewalMargin = 5 * time.Minute
	// exchangeTimeout bounds one exchange, all its requests and what is sent again of them.
	exchangeTimeout = 2 * time.Minute
	// failureKept is how long a failed renewal other than a rate-limited one is not repeated, at most
	// until the token held expires.
	failureKept = 30 * time.Second
)

var _ github.Credential = (*Installation)(nil)

// An Installation is an installation of an App, named by a repository it is on or by its ID. It is safe
// for concurrent use.
//
// It is the github.Credential of the clients on the API URL of its App. They share one token, whose
// renewal starts with the first request in its last five minutes, or when GitHub rejects it.
//
// Formatting or marshalling an Installation writes a placeholder in its place.
type Installation struct {
	placeholder

	app *App
	// id is the ID the installation is named by, zero when it is named by a repository.
	id int64
	// lookup is the path that answers with the installation of the repository, empty beside an id.
	lookup string
	narrow narrowing
	// filter holds the token. A copy of the Installation shares it.
	filter httpclient.Filter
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
// all, or an empty one, is a *httpclient.ConfigError from Installation and InstallationByID, so that a
// list computed empty never becomes a token for every repository.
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
// *httpclient.ConfigError from Installation and InstallationByID, so that it never becomes a token with
// every permission.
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
	lookup, err := installationPath(owner, repo)
	if err != nil {
		return nil, err
	}

	return a.narrowed(&Installation{app: a, lookup: lookup}, opts)
}

// InstallationByID returns the installation of a whose ID is id. It sends no request, and an exchange
// for its token looks nothing up. Without an option the token reaches every repository and has every
// permission of the installation. An id of 0 or below is a *httpclient.ConfigError.
//
// It stays the installation of one account: unlike one named by owner and repo, it does not follow a
// repository that moves to another account.
func (a *App) InstallationByID(id int64, opts ...InstallationOption) (*Installation, error) {
	if id <= 0 {
		return nil, refused("ID", "is not the ID of an installation")
	}

	return a.narrowed(&Installation{app: a, id: id}, opts)
}

// narrowed returns i with opts applied and the Filter that holds its token.
func (a *App) narrowed(i *Installation, opts []InstallationOption) (*Installation, error) {
	for _, opt := range opts {
		if err := opt(&i.narrow); err != nil {
			return nil, err
		}
	}

	filter, err := httpclient.OAuth2(&tokenSource{installation: i},
		httpclient.WithOAuth2BoundOrigin(a.apiURL),
		httpclient.WithOAuth2RefreshMargin(renewalMargin),
		httpclient.WithOAuth2RefreshTimeout(exchangeTimeout),
		httpclient.WithOAuth2Clock(a.clock))
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}

	i.filter = filter

	return i, nil
}

// Filter returns the Filter that sends the installation's token to the origin of apiURL, the same one
// at each call. An apiURL other than the App's, spelled as github.WithAPIURL was given it but for a
// trailing slash, is a *httpclient.ConfigError.
//
// A request in the last five minutes of the token held is sent with it at once, and the exchange for
// the next token runs beside it, possibly until after the request has returned. Its failure reaches no
// request that is sent with the token held.
//
// A request waits for an exchange when no token is held, or the one held has expired or met a 401. Each
// exchange has two minutes, is shared by every request waiting and is not ended by the context of any.
// When it fails, the request fails with ErrNotInstalled or an error of package github, or with a
// *httpclient.TokenEndpointError when the exchange ran out of time. The error for a repository without
// the App, or for an ID that names no installation of it, matches github.ErrNotFound too, so
// ErrNotInstalled is asked for first. That for a suspended installation matches github.ErrSuspended and
// github.ErrForbidden, so github.ErrSuspended is asked for first.
//
// An exchange that fails in the last five minutes of the token held is not repeated at each request: a
// rate-limited one not before its RetryAt, any other not for 30 seconds, and neither past the expiry of
// that token. Any other failed exchange is repeated by the next request that needs a token.
//
// A 401 has the request, a write included, sent once more with another token, and fails it with the
// error of the exchange when that gives none. While a failed exchange is not repeated, a 401 starts none
// either and fails the request with the error of the failed one. A second 401 is a
// *github.TokenRejectedError, and so is a first one that answers a redirected request, which is not sent
// again: the next request gets another token.
func (i *Installation) Filter(apiURL string) (httpclient.Filter, error) {
	// The Filter sends a request to another origin without a token and without an error.
	if apiURL != i.app.apiURL {
		return nil, refused("BaseURL", "is not the API URL of the App")
	}

	return i.filter, nil
}

// Token exchanges for a new installation token, narrowed as i is, and returns it with its expiry, about
// an hour away. Each call makes an exchange of its own, which costs two requests, or one when i is named
// by ID. The token is not the one the Filter of i holds, which stays as it is, and nothing renews it.
//
// The call ends with ctx, and after two minutes at most, which is a *httpclient.TokenEndpointError. It
// waits on no rate limit: a *github.RateLimitError returns at once. Its other errors are those Filter
// names, and no failed exchange keeps the next call from making one.
func (i *Installation) Token(ctx context.Context) (github.Token, time.Time, error) {
	bounded, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	stop := i.app.clock.AfterFunc(exchangeTimeout, func() {
		cancel(fmt.Errorf("the exchange exceeded its timeout of %v: %w", exchangeTimeout, context.DeadlineExceeded))
	})
	defer stop()

	token, err := i.exchange(bounded)
	if err == nil {
		return github.Token(token.AccessToken), token.Expiry, nil
	}

	if _, limited := errors.AsType[*github.RateLimitError](err); !limited {
		// The exchange can report the end of its context as the cause given to it, or as
		// context.Canceled after the timeout.
		switch {
		case ctx.Err() != nil:
			err = ctx.Err()
		case bounded.Err() != nil:
			err = &httpclient.TokenEndpointError{Err: context.Cause(bounded)}
		}
	}

	return "", time.Time{}, fmt.Errorf("no installation token: %w", err)
}

// installationPath returns the path that answers with the installation of the repository owner/repo.
func installationPath(owner, repo string) (string, error) {
	if !isSegment(owner) {
		return "", refused("Owner", "is not the name of an account")
	}

	if !isSegment(repo) {
		return "", refused("Repo", "is not the name of a repository")
	}

	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/installation", nil
}

// isSegment reports whether name, once escaped, is one segment of a path. A server or proxy can
// resolve a dot segment, or a slash that is escaped, to the path of another endpoint.
func isSegment(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

// tokenSource is the httpclient.TokenSource that exchanges for the token of an Installation. It keeps
// the error of an exchange that fails while the last token is due for renewal and unexpired. httpclient
// asks it again at each request then, so without the error each would start another exchange, after a
// rate limit too, and no caller would see that it fails. It keeps no other error.
type tokenSource struct {
	installation *Installation

	// mu is not held during an exchange: httpclient can start one while another still hangs.
	mu sync.Mutex
	// failure is the error that stands for an exchange before retryAt, which is never past expiry.
	failure error
	retryAt time.Time
	// expiry is that of the last token returned, zero before the first.
	expiry time.Time
}

// Token returns a new installation token, or the error kept of a failed exchange. ctx holds the values
// of the request that started the exchange, but httpclient.Attributes of its own. The caller of any
// waiting request gets the error.
func (s *tokenSource) Token(ctx context.Context) (httpclient.Token, error) {
	if err := s.kept(); err != nil {
		return httpclient.Token{}, err
	}

	token, err := s.installation.exchange(ctx)
	// Only the refresh timeout ends ctx, and httpclient drops a token after it. The exchange can report the
	// end as context.Canceled, which a caller that gets the kept error would take for the end of its own
	// context.
	if _, limited := errors.AsType[*github.RateLimitError](err); ctx.Err() != nil && !limited {
		err = &httpclient.TokenEndpointError{Err: context.Cause(ctx)}
	}

	if err != nil {
		err = fmt.Errorf("no installation token: %w", err)
		s.keep(err)

		return httpclient.Token{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.expiry = token.Expiry

	return token, nil
}

// kept returns the error that stands for an exchange now, nil when one is to be made.
func (s *tokenSource) kept() error {
	now := s.installation.app.clock.Now()

	s.mu.Lock()
	defer s.mu.Unlock()

	if now.Before(s.retryAt) {
		return s.failure
	}

	return nil
}

// keep has err stand for the exchanges until GitHub's rate limit ends, or for failureKept, but not past
// the expiry of the last token. While that token is not due for renewal, no error stands.
func (s *tokenSource) keep(err error) {
	now := s.installation.app.clock.Now()

	retryAt := now.Add(failureKept)
	if limit, ok := errors.AsType[*github.RateLimitError](err); ok {
		retryAt = limit.RetryAt
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if now.Before(s.expiry.Add(-renewalMargin)) {
		return
	}

	if s.expiry.Before(retryAt) {
		retryAt = s.expiry
	}

	s.failure, s.retryAt = err, retryAt
}

// exchange returns a new installation token. Its errors quote no token.
func (i *Installation) exchange(ctx context.Context) (httpclient.Token, error) {
	id := i.id
	if id == 0 {
		// A repository moved to another account can have another installation while the old one still
		// exists, so each exchange asks which it is.
		var err error
		if id, err = i.lookUpID(ctx); err != nil {
			return httpclient.Token{}, err
		}
	}

	token, err := i.tokenOf(ctx, id)

	return token, notInstalled(err)
}

// notInstalled returns err, matching ErrNotInstalled too when it is a 404.
func notInstalled(err error) error {
	if errors.Is(err, github.ErrNotFound) {
		return fmt.Errorf("%w: %w", ErrNotInstalled, err)
	}

	return err
}

// tokenOf returns a new token of the installation id.
func (i *Installation) tokenOf(ctx context.Context, id int64) (httpclient.Token, error) {
	req := rest.Request{Method: http.MethodPost, Path: fmt.Sprintf("/app/installations/%d/access_tokens", id)}
	if i.narrow.Repositories != nil || i.narrow.Permissions != nil {
		req.Body = i.narrow
	}

	// A token whose answer is lost is unused until it expires, so the request is sent again like a read.
	resp, err := i.app.exchanges.Read(ctx, req)
	if err != nil {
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

// lookUpID asks for the id of the installation.
func (i *Installation) lookUpID(ctx context.Context) (int64, error) {
	info, err := readInstallation(ctx, i.app.exchanges, i.lookup)
	if err != nil {
		return 0, err
	}

	return info.ID, nil
}
