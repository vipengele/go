package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// callbackConnTimeout is how long a connection to the callback server may take to send its request, or
	// stay idle. Without it, any account of the machine can hold silent connections for the whole sign-in.
	callbackConnTimeout = 5 * time.Second
	// callbackHeaderBytes bounds the request line and headers, which hold the callback URL and the
	// cookies of 127.0.0.1. A browser sends there the cookies of every local application, on any port,
	// and a bound below their size fails the sign-in.
	callbackHeaderBytes = 64 << 10
)

// SignIn signs a person in through their browser and returns the Tokens. It waits for them until ctx
// ends, so give it a context the person can cancel or one with a deadline. When it returns, nothing
// listens any more.
//
// open is given the provider's authorization URL and opens it in the browser. It returns once the
// browser has been asked, without waiting for the browser to exit, and when ctx ends. An error it
// returns ends the sign-in and is wrapped as it is, so it must not quote the URL.
//
// The URL holds the state and the PKCE challenge. When open passes it to a command, it is a process
// argument, which the other accounts of the machine can read. One that reads it and reaches the callback
// first can sign the person in to an account of its own. Calling an API of the operating system instead
// of a command keeps the URL out of the process list only where the system hands it to the browser
// without a command line, as macOS does. On Linux the desktop can itself start the browser with the URL
// as an argument, so calling an API does not avoid the exposure there.
//
// The URL also carries every value of Config.AuthParams and any query of Config.AuthorizationURL, so
// neither may hold anything private, such as an email address in login_hint or a token in id_token_hint.
//
// An authorization that was denied is an *AuthorizationError. A failed exchange of the code is a
// *httpclient.TokenRefusedError or a *httpclient.TokenEndpointError. When ctx ends first, the error
// matches its Err.
func (c *Client) SignIn(ctx context.Context, open func(ctx context.Context, authorizationURL string) error) (Tokens, error) {
	if open == nil {
		return Tokens{}, &ConfigError{Field: "open", Reason: "is nil"}
	}

	// The address is a literal, since the name localhost can also lead to ::1, where another program
	// may listen on the same port.
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return Tokens{}, fmt.Errorf("oauth: listen for the callback: %w", err)
	}

	redirectURI := "http://" + listener.Addr().String() + callbackPath
	verifier := randomText()

	h := &callbackHandler{state: randomText(), result: make(chan callbackResult, 1)}
	authorizationURL := c.authorizationURL(redirectURI, h.state, verifier)

	code, err := h.wait(ctx, listener, c.callbackConnTimeout, func() error { return open(ctx, authorizationURL) })
	if err != nil {
		return Tokens{}, err
	}

	t, err := c.requestTokens(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	})
	if err != nil {
		return Tokens{}, err
	}

	return t, nil
}

// wait serves h on listener, calls open and returns the code of the callback. It closes listener and
// every connection before it returns. A connection is closed earlier when it keeps the server waiting
// for timeout.
func (h *callbackHandler) wait(
	ctx context.Context, listener net.Listener, timeout time.Duration, open func() error,
) (string, error) {
	// net/http would otherwise report to the process's default logger.
	server := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: timeout,
		ReadTimeout:       timeout,
		IdleTimeout:       timeout,
		MaxHeaderBytes:    callbackHeaderBytes,
		ErrorLog:          log.New(io.Discard, "", 0),
	}

	// serveErr is set once served is closed.
	var serveErr error

	served := make(chan struct{})

	go func() {
		defer close(served)

		serveErr = server.Serve(listener)
	}()

	// Close rather than Shutdown, which would wait for a connection a browser opened ahead of need.
	stop := func() {
		_ = server.Close()
		// A Close that comes before Serve has registered the listener leaves it to Serve to close.
		<-served
	}

	if err := open(); err != nil {
		stop()

		// open can fail because ctx ended without saying so, as a killed command does.
		if ctx.Err() != nil {
			return "", fmt.Errorf("oauth: open the browser: %w: %w", ctx.Err(), err)
		}

		return "", fmt.Errorf("oauth: open the browser: %w", err)
	}

	select {
	case result := <-h.result:
		stop()

		return result.code, result.err
	case <-ctx.Done():
		stop()

		return "", fmt.Errorf("oauth: waiting for the browser: %w", ctx.Err())
	case <-served:
		_ = server.Close()

		return "", fmt.Errorf("oauth: serve the callback: %w", serveErr)
	}
}

// authorizationURL returns the authorization request, keeping the query the endpoint already has.
func (c *Client) authorizationURL(redirectURI, state, verifier string) string {
	challenge := sha256.Sum256([]byte(verifier))

	// New has parsed the URL.
	u, _ := url.Parse(c.cfg.AuthorizationURL)
	q := u.Query()

	for name, value := range c.cfg.AuthParams {
		q.Set(name, value)
	}

	if len(c.cfg.Scopes) > 0 {
		q.Set("scope", strings.Join(c.cfg.Scopes, " "))
	}

	q.Set("response_type", "code")
	q.Set("client_id", c.cfg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()

	return u.String()
}

// randomText returns 32 random bytes in 43 characters, the shortest verifier RFC 7636 allows.
func randomText() string {
	b := make([]byte, 32)
	// Read never fails: it ends the program when the system has no randomness.
	_, _ = rand.Read(b)

	return base64.RawURLEncoding.EncodeToString(b)
}
