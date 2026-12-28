package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/github"
	"go.vipengele.org/github/internal/rest"
	"go.vipengele.org/httpclient"
)

// An App is a GitHub App, which authenticates with its private key. It is safe for concurrent use.
//
// Formatting or marshalling an App writes a placeholder in its place.
type App struct {
	placeholder

	rest *rest.Client
	// exchanges sends the requests that end in an installation token. It never waits on a rate limit.
	exchanges *rest.Client
	apiURL    string
	clock     clock.Clock
}

// New returns the App whose id is its App id or its client id, which GitHub recommends. userAgent
// names the tool, and New refuses it empty. key is the App's private key, an RSA key as a PEM block
// in PKCS#1 or PKCS#8 form; an error about it quotes none of it.
//
// opts apply to the requests the App sends as itself. WithRateLimitCeiling has no effect on the
// exchange for an installation token, which returns its *github.RateLimitError at once.
func New(userAgent, id string, key []byte, opts ...github.Option) (*App, error) {
	if id == "" {
		return nil, refused("ID", "is empty")
	}

	private, err := parseKey(key)
	if err != nil {
		return nil, err
	}

	apiURL, clk := rest.APIURL(opts...), rest.Clock(opts...)

	bearer, err := rest.Bearer(apiURL, func() (string, error) {
		return signJWT(private, id, clk.Now())
	})
	if err != nil {
		return nil, err
	}

	client, err := rest.New(userAgent, bearer, opts...)
	if err != nil {
		return nil, err
	}

	exchanges, err := rest.New(userAgent, bearer, append(slices.Clip(opts), rest.WithRateLimitCeiling(0))...)
	if err != nil {
		return nil, err
	}

	return &App{rest: client, exchanges: exchanges, apiURL: apiURL, clock: clk}, nil
}

// Slug returns the App's name in URLs. The App acts under the login "<slug>[bot]".
func (a *App) Slug(ctx context.Context) (string, error) {
	resp, err := a.rest.Read(ctx, rest.Request{Method: http.MethodGet, Path: "/app"})
	if err != nil {
		return "", err
	}

	var answer struct {
		Slug string `json:"slug"`
	}

	if json.Unmarshal(resp.Body, &answer) != nil || answer.Slug == "" {
		return "", errors.New("github: GET /app: the answer holds no slug")
	}

	return answer.Slug, nil
}

func refused(field, reason string) error {
	return fmt.Errorf("github: %w", &httpclient.ConfigError{Field: field, Reason: reason})
}

// placeholder gives a type that embeds it the output of a github.Token.
type placeholder struct{}

// Format writes a placeholder under every verb fmt passes to it, which is each but %p and %T.
func (placeholder) Format(f fmt.State, verb rune) {
	github.Token("").Format(f, verb)
}

// MarshalText returns a placeholder, which JSON and the handlers of log/slog write.
func (placeholder) MarshalText() ([]byte, error) {
	return github.Token("").MarshalText()
}
