package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.vipengele.org/httpclient"
)

// maxResponseBytes caps the response body read from an endpoint.
const maxResponseBytes = 1 << 20

// Refresh obtains new Tokens with refreshToken. Their RefreshToken is the one to use from then on: the
// new one when the provider issued one, and refreshToken otherwise.
//
// A refused grant is a *httpclient.TokenRefusedError and any other failure a
// *httpclient.TokenEndpointError. A provider that replaces refresh tokens can do so in an answer that
// is unusable otherwise: the RefreshToken returned beside an error is then the new one, and the other
// fields are empty. It is refreshToken when the answer held none.
//
// ctx bounds the whole call and should carry a deadline: under the default Transport, an answer that
// stalls after the TLS handshake is bounded by ctx alone.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	t, err := c.requestTokens(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
	if t.RefreshToken == "" {
		t.RefreshToken = refreshToken
	}

	return t, err
}

// Revoke ends token, an access or a refresh token (RFC 7009). Providers commonly end the whole grant
// with its refresh token. A refusal is a *httpclient.TokenRefusedError and any other failure a
// *httpclient.TokenEndpointError; without a Config.RevocationURL it is a *ConfigError.
//
// ctx bounds the whole call and should carry a deadline: under the default Transport, an answer that
// stalls after the TLS handshake is bounded by ctx alone.
func (c *Client) Revoke(ctx context.Context, token string) error {
	if c.cfg.RevocationURL == "" {
		return &ConfigError{Field: "RevocationURL", Reason: "is empty"}
	}

	_, _, err := c.post(ctx, c.cfg.RevocationURL, url.Values{"token": {token}})

	return err
}

// tokenResponse is an answer of the token endpoint. ExpiresIn is raw so that a null is told apart from
// an absent field.
type tokenResponse struct {
	AccessToken  string          `json:"access_token"`
	RefreshToken string          `json:"refresh_token"`
	IDToken      string          `json:"id_token"`
	TokenType    string          `json:"token_type"`
	ExpiresIn    json.RawMessage `json:"expires_in"`
}

// requestTokens sends form to the token endpoint. The Tokens beside an error hold the refresh token of
// an answer that is unusable otherwise, and nothing else.
func (c *Client) requestTokens(ctx context.Context, form url.Values) (Tokens, error) {
	status, body, err := c.post(ctx, c.cfg.TokenURL, form)
	if err != nil {
		return Tokens{}, err
	}

	now := c.clock.Now()

	var tr tokenResponse

	// The decoder's error is dropped: its text can quote a value of the body.
	if json.Unmarshal(body, &tr) != nil {
		return Tokens{RefreshToken: tr.RefreshToken},
			c.endpointError(status, errors.New("the response is not a JSON token response"))
	}

	t := Tokens{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		IDToken:      tr.IDToken,
	}

	var problem string

	switch {
	case !validCredential(tr.AccessToken):
		problem = "the response carries no valid access_token"
	case tr.IDToken != "" && !validCredential(tr.IDToken):
		problem = "the response's id_token is not valid"
	case !strings.EqualFold(tr.TokenType, "bearer"):
		problem = "the response's token_type is not Bearer"
	case tr.ExpiresIn != nil:
		seconds, ok := parseSeconds(tr.ExpiresIn)
		if !ok {
			problem = "the response's expires_in is not a positive whole number of seconds"
		}

		t.Expiry = now.Add(time.Duration(seconds) * time.Second)
	}

	if problem != "" {
		return Tokens{RefreshToken: tr.RefreshToken}, c.endpointError(status, errors.New(problem))
	}

	return t, nil
}

// validCredential reports whether s can be sent in an Authorization header.
func validCredential(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= 0x20 || r == 0x7f })
}

// parseSeconds reads a number, or a string holding one, as a lifetime a time.Duration can hold.
func parseSeconds(raw json.RawMessage) (int64, bool) {
	var number json.Number
	if json.Unmarshal(raw, &number) != nil {
		return 0, false
	}

	seconds, err := number.Int64()
	if err != nil || seconds <= 0 || seconds > math.MaxInt64/int64(time.Second) {
		return 0, false
	}

	return seconds, true
}

// post sends form, with the client's credentials, to endpoint and returns the status and body of a 2xx
// answer. Every error is a *httpclient.TokenRefusedError or a *httpclient.TokenEndpointError with a
// fixed cause.
func (c *Client) post(ctx context.Context, endpoint string, form url.Values) (int, []byte, error) {
	failed := func(status int, cause error) error {
		return &httpclient.TokenEndpointError{Endpoint: endpoint, StatusCode: status, Err: cause}
	}

	form.Set("client_id", c.cfg.ClientID)

	if c.secret != "" {
		form.Set("client_secret", c.secret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, failed(0, errors.New("the request could not be built"))
	}

	// Without GetBody no Transport can replay the form to another host on a 307 or 308.
	req.GetBody = nil
	// An idle connection would keep its goroutines for minutes after the last request.
	req.Close = true

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return 0, nil, failed(0, fixedCause(ctx, err, "the request failed"))
	}

	defer func() { _ = resp.Body.Close() }()

	refused := resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized
	if !refused && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		return 0, nil, failed(resp.StatusCode, errors.New("the endpoint answered an unexpected status"))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))

	switch {
	// A read that ctx ended is that of ctx, whatever the status.
	case err != nil && ctx.Err() != nil:
		return 0, nil, failed(resp.StatusCode, fixedCause(ctx, err, "the response body could not be read"))
	case refused:
		var answer struct {
			Error string `json:"error"`
		}

		// While ctx lasts, a body that cannot be read or decoded leaves the code empty; the status alone
		// is a refusal.
		_ = json.Unmarshal(body, &answer)

		return 0, nil, &httpclient.TokenRefusedError{
			Endpoint: endpoint, StatusCode: resp.StatusCode, Code: tokenErrorCode(answer.Error),
		}
	case err != nil:
		return 0, nil, failed(resp.StatusCode, fixedCause(ctx, err, "the response body could not be read"))
	case len(body) > maxResponseBytes:
		return 0, nil, failed(resp.StatusCode, &httpclient.ResponseTooLargeError{Limit: maxResponseBytes})
	}

	return resp.StatusCode, body, nil
}

// endpointError returns the failure of an answer of the token endpoint. cause quotes none of it.
func (c *Client) endpointError(status int, cause error) error {
	return &httpclient.TokenEndpointError{Endpoint: c.cfg.TokenURL, StatusCode: status, Err: cause}
}
