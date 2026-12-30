package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// SignIn signs a person in through their browser and returns the Tokens. It waits for them until ctx
// ends, so give it a context the person can cancel or one with a deadline. When it returns, nothing
// listens any more and the page it wrote is removed.
//
// open is given the file URL of an HTML page, which sends the browser on to the sign-in. It returns once
// the browser has been asked, without waiting for the browser to exit, and when ctx ends; an error it
// returns ends the sign-in. The page is in a new directory under os.TempDir that only this account can
// enter (on Windows the new directory has the permissions of its parent), so the browser has to run as
// this account and be able to read a file there. One confined to a sandbox may not, and then the sign-in lasts until ctx ends; WithPageDir names a directory that
// browser can read, such as a non-hidden one in the home directory. A command that opens files, such as
// open on macOS, picks the application registered for .html files, which may not be the browser. The
// page works once (see the package documentation), so open does not follow it itself.
//
// An authorization that was denied is an *AuthorizationError. A failed exchange of the code is a
// *httpclient.TokenRefusedError or a *httpclient.TokenEndpointError. When ctx ends first, the error
// matches its Err.
func (c *Client) SignIn(ctx context.Context, open func(ctx context.Context, pageURL string) error) (Tokens, error) {
	if open == nil {
		return Tokens{}, &ConfigError{Field: "open", Reason: "is nil"}
	}

	// The address is a literal, since the name localhost can also lead to ::1, where another program
	// may listen on the same port.
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return Tokens{}, fmt.Errorf("oauth: listen for the callback: %w", err)
	}

	origin := "http://" + listener.Addr().String()
	redirectURI := origin + callbackPath
	verifier := randomText()

	h := &callbackHandler{link: randomText(), state: randomText(), result: make(chan callbackResult, 1)}
	h.authorizationURL = c.authorizationURL(redirectURI, h.state, verifier)

	pageURL, remove, err := writeLinkPage(c.pageDir, origin+linkPath+h.link)
	if err != nil {
		_ = listener.Close()

		return Tokens{}, fmt.Errorf("oauth: write the page that opens the sign-in: %w", err)
	}
	defer remove()

	code, err := h.wait(ctx, listener, func() error { return open(ctx, pageURL) })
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

// writeLinkPage writes an HTML page that sends the browser to link, in a new directory under pageDir, or
// under os.TempDir when pageDir is empty. It returns the file URL of the page and the function that
// removes it. The URL becomes a process argument, which other accounts can read, so the
// link is only in the file, which they cannot.
func writeLinkPage(pageDir, link string) (fileURL string, remove func(), err error) {
	var body strings.Builder

	err = template.Must(template.New("").Parse(`<!doctype html><html lang="en"><meta charset="utf-8">`+
		`<meta http-equiv="refresh" content="0;url={{.}}"><title>Sign-in</title><p>Opening the sign-in.</p></html>
`)).Execute(&body, link)
	if err != nil {
		return "", nil, err
	}

	if pageDir == "" {
		pageDir = os.TempDir()
	}

	// A file URL has no relative form, and either directory may be relative.
	parent, err := filepath.Abs(pageDir)
	if err != nil {
		return "", nil, err
	}

	// MkdirTemp creates the directory with mode 0700.
	dir, err := os.MkdirTemp(parent, "sign-in-")
	if err != nil {
		return "", nil, err
	}

	// A page left behind leads nowhere, since the listener is closed by then.
	remove = func() { _ = os.RemoveAll(dir) }

	file := filepath.Join(dir, "sign-in.html")
	if err := os.WriteFile(file, []byte(body.String()), 0o600); err != nil {
		remove()

		return "", nil, err
	}

	path := filepath.ToSlash(file)
	if !strings.HasPrefix(path, "/") {
		// A Windows path starts with its drive letter.
		path = "/" + path
	}

	return (&url.URL{Scheme: "file", Path: path}).String(), remove, nil
}

// wait serves h on listener, calls open and returns the code of the callback. It closes listener and
// every connection before it returns.
func (h *callbackHandler) wait(ctx context.Context, listener net.Listener, open func() error) (string, error) {
	// net/http would otherwise report to the process's default logger.
	server := &http.Server{Handler: h, ErrorLog: log.New(io.Discard, "", 0)}
	served := make(chan error, 1)

	go func() { served <- server.Serve(listener) }()

	// Close rather than Shutdown, which would wait for a connection a browser opened ahead of need.
	stop := func() {
		_ = server.Close()
		// A Close that comes before Serve has registered the listener leaves it to Serve to close.
		<-served
	}

	if err := open(); err != nil {
		stop()

		return "", fmt.Errorf("oauth: open the browser: %w", err)
	}

	select {
	case result := <-h.result:
		stop()

		return result.code, result.err
	case <-ctx.Done():
		stop()

		return "", fmt.Errorf("oauth: waiting for the browser: %w", ctx.Err())
	case err := <-served:
		_ = server.Close()

		return "", fmt.Errorf("oauth: serve the callback: %w", err)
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
