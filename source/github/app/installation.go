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

// ErrNotInstalled matches the error for a repository the App is not installed on. GitHub answers the
// same for a repository that does not exist. The error wraps the *github.StatusError.
var ErrNotInstalled = errors.New("github: the App is not installed on the repository")

const (
	// renewalMargin is how long before its expiry a token is replaced. Every attempt of a call carries
	// the token the call started with, so it is longer than the waits of a call under the default
	// rate-limit ceiling. A call that waits past it can meet a 401, which exchanges once more.
	renewalMargin = 5 * time.Minute
	// exchangeTimeout bounds one exchange, all its requests and what is sent again of them.
	// renewalTimeout bounds one that begins in the last renewalMargin of the last token.
	exchangeTimeout = 2 * time.Minute
	// renewalTimeout bounds an exchange that begins while the last token is due for renewal and
	// unexpired, since every request waits for it though that token still serves. An exchange that a 401
	// forces in that time has the same bound.
	renewalTimeout = 10 * time.Second
	// failureKept is how long a failed renewal other than a rate-limited one is not repeated, at most
	// until the token held expires.
	failureKept = 30 * time.Second
)

var _ github.Credential = (*Installation)(nil)

// An Installation is the installation of an App on a repository. It is safe for concurrent use.
//
// It is the github.Credential of the clients on the API URL of its App. They share one token, which
// is replaced five minutes before it expires, or when GitHub rejects it.
//
// Formatting or marshalling an Installation writes a placeholder in its place.
type Installation struct {
	placeholder

	app *App
	// lookup is the path that answers with the installation of the repository.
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
	}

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
// A request that needs a new token waits for one exchange, shared by every request waiting and not
// ended by the context of any. When the exchange fails, the request is sent with the token held while
// that is unexpired. With none, the request fails with ErrNotInstalled or an error of package github,
// or with a *httpclient.TokenEndpointError when the exchange ran out of time. The error for a
// repository without the App matches github.ErrNotFound too, so ErrNotInstalled is asked for first.
//
// An exchange has two minutes, but ten seconds when it begins in the last five minutes of the last
// token, also when a 401 forces it.
//
// An exchange that fails in the last five minutes of the last token is not repeated at once: a
// rate-limited one not before its RetryAt, any other not for 30 seconds, and neither past the expiry of
// that token. Until then its error stands for the exchange. Any other failed exchange is repeated by the
// next request that needs a token.
//
// A 401 has the request, a write included, sent once more with another token, and fails it with the
// error of the exchange when that gives none. A second 401 is a *github.TokenRejectedError.
func (i *Installation) Filter(apiURL string) (httpclient.Filter, error) {
	// The Filter sends a request to another origin without a token and without an error.
	if apiURL != i.app.apiURL {
		return nil, refused("BaseURL", "is not the API URL of the App")
	}

	return i.filter, nil
}

// isSegment reports whether name, once escaped, is one segment of a path. A server or proxy can
// resolve a dot segment, or a slash that is escaped, to the path of another endpoint.
func isSegment(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

// tokenSource is the httpclient.TokenSource that exchanges for the token of an Installation. It keeps
// the error of an exchange that fails while the last token is due for renewal and unexpired, since
// httpclient asks it again at each request then. It keeps no other error.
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
// of the request that started the exchange, whose error the caller of any waiting request gets.
func (s *tokenSource) Token(ctx context.Context) (httpclient.Token, error) {
	if err := s.kept(); err != nil {
		return httpclient.Token{}, err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	if s.renews() {
		stop := s.installation.app.clock.AfterFunc(renewalTimeout, func() {
			cancel(fmt.Errorf("github: the renewal exceeded its timeout of %v: %w", renewalTimeout, context.DeadlineExceeded))
		})
		defer stop()
	}

	token, err := s.installation.exchange(withoutAttributes{ctx})
	// Only renewalTimeout and the refresh timeout end ctx, and httpclient drops a token after the latter.
	// The exchange can report the end as context.Canceled, which a later caller would take for the end of
	// its own context.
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

	s.failure, s.expiry = nil, token.Expiry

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

// renews reports whether the last token is due for renewal and unexpired.
func (s *tokenSource) renews() bool {
	now := s.installation.app.clock.Now()

	s.mu.Lock()
	defer s.mu.Unlock()

	return !now.Before(s.expiry.Add(-renewalMargin)) && now.Before(s.expiry)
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

	// failure is nil here: the exchange that returned the token cleared it.
	if now.Before(s.expiry.Add(-renewalMargin)) {
		return
	}

	if s.expiry.Before(retryAt) {
		retryAt = s.expiry
	}

	s.failure, s.retryAt = err, retryAt
}

// withoutAttributes is its parent context with the httpclient.Attributes hidden. httpclient adds to the
// Attributes a context already carries, so without it the requests of an exchange read those of the
// caller's request and write their own into them.
type withoutAttributes struct {
	context.Context
}

func (c withoutAttributes) Value(key any) any {
	value := c.Context.Value(key)
	if _, ok := value.(*httpclient.Attributes); ok {
		return nil
	}

	return value
}

// exchange returns a new installation token. Its errors quote no token.
func (i *Installation) exchange(ctx context.Context) (httpclient.Token, error) {
	// A repository moved to another account can have another installation while the old one still
	// exists, so each exchange asks which it is.
	id, err := i.lookUpID(ctx)
	if err != nil {
		return httpclient.Token{}, err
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
	resp, err := i.app.exchanges.Read(ctx, rest.Request{Method: http.MethodGet, Path: i.lookup})
	if err != nil {
		return 0, notInstalled(err)
	}

	var answer struct {
		ID int64 `json:"id"`
	}

	if json.Unmarshal(resp.Body, &answer) != nil || answer.ID <= 0 {
		return 0, fmt.Errorf("github: GET %s: the answer holds no installation id", i.lookup)
	}

	return answer.ID, nil
}
