package oauth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/oauth"
)

const (
	clientSecret = "s3cret-client"
	code         = "s3cret-code"
	accessToken  = "s3cret-access"
	refreshToken = "s3cret-refresh"
	newRefresh   = "s3cret-rotated"
)

// provider is an authorization server. It checks each request as a strict one does and records the
// secrets it saw, for the tests that hold them out of errors.
type provider struct {
	*httptest.Server

	mu         sync.Mutex
	authorize  url.Values
	tokenForms []url.Values
	revoked    []string
	// answer replaces the answer of the token endpoint to a valid request.
	answer http.HandlerFunc
}

func newProvider(t *testing.T) *provider {
	t.Helper()

	p := &provider{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /authorize", p.serveAuthorize)
	mux.HandleFunc("POST /token", p.serveToken)
	mux.HandleFunc("POST /revoke", p.serveRevoke)
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)

	return p
}

func (p *provider) config() oauth.Config {
	return oauth.Config{
		AuthorizationURL: p.URL + "/authorize?tenant=one",
		TokenURL:         p.URL + "/token",
		RevocationURL:    p.URL + "/revoke",
		ClientID:         "client-id",
		Scopes:           []string{"openid", "email"},
		AuthParams:       map[string]string{"access_type": "offline", "prompt": "consent"},
	}
}

func (p *provider) client(t *testing.T, opts ...oauth.Option) *oauth.Client {
	t.Helper()

	c, err := oauth.New(p.config(), append([]oauth.Option{oauth.WithClientSecret(clientSecret)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func (p *provider) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.authorize = r.URL.Query()
	p.mu.Unlock()

	http.Redirect(w, r, callbackURL(r.URL.Query(), url.Values{
		"state": {r.URL.Query().Get("state")}, "code": {code},
	}), http.StatusFound)
}

func (p *provider) serveToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()

	p.mu.Lock()
	p.tokenForms = append(p.tokenForms, r.PostForm)
	authorize, answer := p.authorize, p.answer
	p.mu.Unlock()

	if r.PostForm.Get("client_id") != "client-id" || r.PostForm.Get("client_secret") != clientSecret {
		refuse(w, "invalid_client")

		return
	}

	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		challenge := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("code") != code || r.PostForm.Get("redirect_uri") != authorize.Get("redirect_uri") ||
			authorize.Get("code_challenge_method") != "S256" ||
			base64.RawURLEncoding.EncodeToString(challenge[:]) != authorize.Get("code_challenge") {
			refuse(w, "invalid_grant")

			return
		}
	case "refresh_token":
	default:
		refuse(w, "unsupported_grant_type")

		return
	}

	if answer != nil {
		answer(w, r)

		return
	}

	respond(w, map[string]any{
		"access_token": accessToken, "refresh_token": refreshToken, "id_token": idToken(time.Unix(2000000000, 0)),
		"token_type": "Bearer", "expires_in": 3600,
	})
}

func (p *provider) serveRevoke(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("token") != refreshToken {
		refuse(w, "invalid_request")

		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.revoked = append(p.revoked, r.FormValue("token"))
}

func (p *provider) setAnswer(answer http.HandlerFunc) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.answer = answer
}

func (p *provider) authorization() url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.authorize
}

func (p *provider) forms() []url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]url.Values(nil), p.tokenForms...)
}

// secrets are every value of the run that no error or record may hold.
func (p *provider) secrets() []string {
	all := []string{clientSecret, code, accessToken, refreshToken, newRefresh, "eyJ"}
	if s := p.authorization().Get("state"); s != "" {
		all = append(all, s)
	}

	for _, form := range p.forms() {
		if v := form.Get("code_verifier"); v != "" {
			all = append(all, v)
		}
	}

	return all
}

func respond(w http.ResponseWriter, answer map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func respondWith(answer map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { respond(w, answer) }
}

// refuse quotes a secret in the description, as a careless server does.
func refuse(w http.ResponseWriter, errorCode string) {
	w.WriteHeader(http.StatusBadRequest)
	respond(w, map[string]any{"error": errorCode, "error_description": "refused " + code + " " + refreshToken})
}

func refuseWith(errorCode string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { refuse(w, errorCode) }
}

func idToken(expiry time.Time) string {
	encode := base64.RawURLEncoding.EncodeToString

	return encode([]byte(`{"alg":"none"}`)) + "." + encode(fmt.Appendf(nil, `{"exp":%d}`, expiry.Unix())) + ".sig"
}

func callbackURL(authorize, answer url.Values) string {
	return authorize.Get("redirect_uri") + "?" + answer.Encode()
}

// get requests rawURL on a connection of its own and returns the status and body.
func get(rawURL string, follow bool) (*http.Response, string, error) {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	if !follow {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}

	resp, err := client.Get(rawURL)
	if err != nil {
		return nil, "", err
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)

	return resp, string(body), err
}

// pageFile returns the path of the file pageURL names.
func pageFile(pageURL string) (string, error) {
	u, err := url.Parse(pageURL)
	if err != nil {
		return "", err
	}

	if u.Scheme != "file" || u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not the URL of a local file", pageURL)
	}

	path := u.Path
	if filepath.VolumeName(path[1:]) != "" {
		path = path[1:]
	}

	return filepath.FromSlash(path), nil
}

// linkIn returns the link the page at pageURL sends a browser to.
func linkIn(pageURL string) (string, error) {
	file, err := pageFile(pageURL)
	if err != nil {
		return "", err
	}

	body, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}

	refresh := regexp.MustCompile(`<meta http-equiv="refresh" content="0;url=([^"]*)">`).FindSubmatch(body)
	if refresh == nil {
		return "", fmt.Errorf("the page %q sends the browser nowhere", body)
	}

	return html.UnescapeString(string(refresh[1])), nil
}

// browse opens the page at pageURL as a browser does, following it to the callback.
func browse(_ context.Context, pageURL string) error {
	link, err := linkIn(pageURL)
	if err != nil {
		return err
	}

	_, _, err = get(link, true)

	return err
}

// authorizeAt opens the link in the page at pageURL without following the redirect, and returns the
// parameters of the authorization request.
func authorizeAt(pageURL string) (url.Values, error) {
	link, err := linkIn(pageURL)
	if err != nil {
		return nil, err
	}

	resp, _, err := get(link, false)
	if err != nil {
		return nil, err
	}

	u, err := resp.Location()
	if err != nil {
		return nil, err
	}

	return u.Query(), nil
}

func testContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)

	return ctx
}

// checkClean fails when text, or any error err wraps, holds one of secrets.
func checkClean(t *testing.T, err error, secrets []string) {
	t.Helper()

	for ; err != nil; err = errors.Unwrap(err) {
		for _, text := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
			for _, secret := range secrets {
				if strings.Contains(text, secret) {
					t.Errorf("the error %q holds the secret %q", text, secret)
				}
			}
		}
	}
}

// captureLogs sends what the process logs through its default loggers to the buffer it returns.
func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()

	records := &lockedBuffer{}
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()

	slog.SetDefault(slog.New(slog.NewTextHandler(records, &slog.HandlerOptions{Level: slog.LevelDebug - 4})))
	log.SetOutput(records)
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})

	return records
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}
