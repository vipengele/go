package app

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/github"
	"go.vipengele.org/httpclient"
)

const (
	appID       = "Iv1.0123456789abcdef"
	secretToken = "ghs_secretvalue"
	placeheld   = "[REDACTED:credential]"
)

func start() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	return key
}

func pkcs1(key *rsa.PrivateKey) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

func pkcs8(t *testing.T, key any) []byte {
	t.Helper()

	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// received is one request the API got.
type received struct {
	line, jwt, body string
}

// api is a server that answers with the handlers, by method and path as they were sent, and records
// what it got.
type api struct {
	*httptest.Server

	mu       sync.Mutex
	requests []received
}

func newAPI(t *testing.T, handlers map[string]http.HandlerFunc) *api {
	t.Helper()

	a := &api{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}

		line := r.Method + " " + r.URL.EscapedPath()

		a.mu.Lock()
		a.requests = append(a.requests, received{line, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), string(body)})
		a.mu.Unlock()

		handler, ok := handlers[line]
		if !ok {
			t.Errorf("unexpected request %s", line)
			w.WriteHeader(http.StatusTeapot)

			return
		}

		handler(w, r)
	}))
	t.Cleanup(a.Close)

	return a
}

func (a *api) lines() []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	lines := make([]string, 0, len(a.requests))
	for _, r := range a.requests {
		lines = append(lines, r.line)
	}

	return lines
}

func answer(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func newApp(t *testing.T, key *rsa.PrivateKey, apiURL string, opts ...github.Option) *App {
	t.Helper()

	a, err := New("tool", appID, pkcs1(key),
		append([]github.Option{github.WithAPIURL(apiURL), github.WithLogger(logging.Discard())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return a
}

// claimsOf returns the claims of token once its signature is verified with key.
func claimsOf(t *testing.T, key *rsa.PublicKey, token string) map[string]any {
	t.Helper()

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("the JWT has %d parts", len(parts))
	}

	decoded := make([][]byte, 3)

	for n, part := range parts {
		var err error
		if decoded[n], err = base64.RawURLEncoding.DecodeString(part); err != nil {
			t.Fatal(err)
		}
	}

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], decoded[2]); err != nil {
		t.Errorf("the signature: %v", err)
	}

	var header, claims map[string]any
	if err := errors.Join(json.Unmarshal(decoded[0], &header), json.Unmarshal(decoded[1], &claims)); err != nil {
		t.Fatal(err)
	}

	if header["alg"] != "RS256" || header["typ"] != "JWT" {
		t.Errorf("header = %v", header)
	}

	return claims
}

func TestSlugIsReadWithASignedJWT(t *testing.T) {
	key := newKey(t)
	clock := clocktest.New(start())

	for name, encoded := range map[string][]byte{"PKCS#1": pkcs1(key), "PKCS#8": pkcs8(t, key)} {
		s := newAPI(t, map[string]http.HandlerFunc{"GET /app": answer(200, `{"slug":"my-app"}`)})

		a, err := New("tool", appID, encoded, github.WithAPIURL(s.URL), github.WithClock(clock), github.WithLogger(logging.Discard()))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		slug, err := a.Slug(t.Context())
		if err != nil || slug != "my-app" {
			t.Fatalf("%s: Slug() = %q, %v", name, slug, err)
		}

		claims := claimsOf(t, &key.PublicKey, s.requests[0].jwt)
		want := map[string]any{
			"iss": appID,
			"iat": float64(start().Add(-time.Minute).Unix()),
			"exp": float64(start().Add(9 * time.Minute).Unix()),
		}

		if fmt.Sprint(claims) != fmt.Sprint(want) {
			t.Errorf("%s: claims = %v, want %v", name, claims, want)
		}
	}
}

func TestAnAnswerWithoutASlugIsAnError(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{"GET /app": answer(200, `{}`)})

	if slug, err := newApp(t, newKey(t), s.URL).Slug(t.Context()); err == nil || slug != "" {
		t.Errorf("Slug() = %q, %v, want an empty slug and an error", slug, err)
	}
}

func TestSlugWaitsUnderTheCallersCeiling(t *testing.T) {
	var limited sync.Once

	s := newAPI(t, map[string]http.HandlerFunc{"GET /app": func(w http.ResponseWriter, r *http.Request) {
		handler := answer(200, `{"slug":"my-app"}`)

		limited.Do(func() {
			w.Header().Set("Retry-After", "0")

			handler = answer(429, "")
		})
		handler(w, r)
	}})

	if slug, err := newApp(t, newKey(t), s.URL).Slug(t.Context()); err != nil || slug != "my-app" {
		t.Errorf("Slug() = %q, %v", slug, err)
	}
}

// A sleepClock is a manual clock on which every sleep ends at once, moving the clock by its length.
type sleepClock struct{ *clocktest.Manual }

func (c sleepClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)

	return ctx.Err()
}

func TestAKeyThatCannotSignFailsTheCallUnsent(t *testing.T) {
	// crypto/rsa refuses to make and to use a key below 1024 bits, unless rsa1024min is 0.
	t.Setenv("GODEBUG", "rsa1024min=0")

	small, err := rsa.GenerateKey(rand.Reader, 512)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("GODEBUG", "rsa1024min=1")

	if token, err := signJWT(small, appID, start()); token != "" || err == nil {
		t.Errorf("signJWT() = %q, %v, want no JWT and an error", token, err)
	}

	s := newAPI(t, map[string]http.HandlerFunc{"GET /app": answer(200, `{"slug":"my-app"}`)})

	_, err = newApp(t, small, s.URL).Slug(t.Context())
	if err == nil || !strings.Contains(err.Error(), "signing the JWT of the App") {
		t.Errorf("err = %v, want the failure to sign", err)
	}

	if got := s.lines(); len(got) != 0 {
		t.Errorf("sent %v without a JWT", got)
	}
}

func TestAJWTIsSignedAfterTheWaitForARateLimit(t *testing.T) {
	const wait = 30 * time.Minute

	var limited sync.Once

	s := newAPI(t, map[string]http.HandlerFunc{"GET /app": func(w http.ResponseWriter, r *http.Request) {
		handler := answer(200, `{"slug":"my-app"}`)

		limited.Do(func() {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())))

			handler = answer(429, "")
		})
		handler(w, r)
	}})

	key := newKey(t)
	clock := sleepClock{clocktest.New(start())}

	a := newApp(t, key, s.URL, github.WithClock(clock), github.WithRateLimitCeiling(time.Hour))
	if _, err := a.Slug(t.Context()); err != nil {
		t.Fatal(err)
	}

	if lines := s.lines(); len(lines) != 2 || !clock.Now().Equal(start().Add(wait)) {
		t.Fatalf("requests = %v, the clock reads %v", lines, clock.Now())
	}

	exp, _ := claimsOf(t, &key.PublicKey, s.requests[1].jwt)["exp"].(float64)
	if expiry := time.Unix(int64(exp), 0); !expiry.After(clock.Now()) {
		t.Errorf("the JWT sent at %v expired at %v", clock.Now(), expiry.UTC())
	}
}

func TestARejectedJWTIsATokenRejectedError(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{"GET /app": answer(401, "")})
	slug, err := newApp(t, newKey(t), s.URL).Slug(t.Context())
	if slug != "" {
		t.Errorf("Slug() = %q beside its error", slug)
	}

	var rejected *github.TokenRejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("err = %v", err)
	}

	assertHoldsNone(t, fmt.Sprintf("%v %+v", err, err), s.requests[0].jwt)
}

func TestNewRefusesWhatCannotSign(t *testing.T) {
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	good := pkcs1(newKey(t))
	block, _ := pem.Decode(good)
	truncated := pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: block.Bytes[:len(block.Bytes)/2]})

	for name, tc := range map[string]struct {
		id  string
		key []byte
	}{
		"an empty id":     {"", good},
		"no key":          {appID, nil},
		"no PEM":          {appID, []byte("ghs_notakey")},
		"a truncated key": {appID, truncated},
		"an EC key":       {appID, pkcs8(t, ec)},
	} {
		_, err := New("tool", tc.id, tc.key)

		var config *httpclient.ConfigError
		if !errors.As(err, &config) {
			t.Errorf("%s: err = %v, want a *httpclient.ConfigError", name, err)

			continue
		}

		for line := range strings.Lines(string(tc.key)) {
			if strings.Contains(err.Error(), strings.TrimSpace(line)) {
				t.Errorf("%s: the error quotes the key: %v", name, err)
			}
		}
	}

	if _, err := New("", appID, good); err == nil {
		t.Error("New() built an App without a user agent")
	}
}

func TestNewRefusesAnAPIURLThatDoesNotParse(t *testing.T) {
	const password = "hunter2"

	_, err := New("tool", appID, pkcs1(newKey(t)), github.WithAPIURL("https://user:"+password+"@github.example.com/%zz"))

	var config *httpclient.ConfigError
	if !errors.As(err, &config) {
		t.Fatalf("err = %v, want a *httpclient.ConfigError", err)
	}

	assertHoldsNone(t, fmt.Sprintf("%v %+v", err, err), password)
}

func TestNewRefusesAnAPIURLThatSendsTheJWTUnencrypted(t *testing.T) {
	_, err := New("tool", appID, pkcs1(newKey(t)), github.WithAPIURL("http://github.example.com/api/v3"))

	if !isA[*httpclient.ConfigError](err) {
		t.Errorf("err = %v, want a *httpclient.ConfigError", err)
	}
}

func TestNewLeavesTheCallersOptionsAsTheyAre(t *testing.T) {
	opts := make([]github.Option, 1, 2)
	opts[0] = github.WithLogger(logging.Discard())

	if _, err := New("tool", appID, pkcs1(newKey(t)), opts...); err != nil {
		t.Fatal(err)
	}

	if opts[:2][1] != nil {
		t.Error("New() wrote to the array of the caller's options")
	}
}

func TestAnAppAndAnInstallationAreNeverWritten(t *testing.T) {
	key := newKey(t)
	app := newApp(t, key, "https://api.github.com")

	installation, err := app.Installation("o", "r")
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer

	for _, value := range []any{app, *app, installation, *installation} {
		var texts []string

		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			texts = append(texts, fmt.Sprintf(verb, value))
		}

		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}

		texts = append(texts, string(encoded))

		for _, handler := range []slog.Handler{slog.NewTextHandler(&out, nil), slog.NewJSONHandler(&out, nil)} {
			out.Reset()
			slog.New(handler).Info("m", "v", value)
			texts = append(texts, out.String())
		}

		for _, text := range texts {
			if !strings.Contains(text, placeheld) || strings.Contains(text, "0x") {
				t.Errorf("%T is written as %s", value, text)
			}
		}
	}

	// fmt calls no method of a value in an unexported field.
	holder := struct {
		app          App
		installation Installation
	}{*app, *installation}

	for _, verb := range []string{"%v", "%+v", "%#v", "%x"} {
		assertHoldsNone(t, fmt.Sprintf(verb, holder), key.D.String(), key.D.Text(16), key.Primes[0].String(), key.Primes[0].Text(16))
	}
}

// assertHoldsNone fails when text holds one of secrets.
func assertHoldsNone(t *testing.T, text string, secrets ...string) {
	t.Helper()

	if slices.ContainsFunc(secrets, func(secret string) bool { return strings.Contains(text, secret) }) {
		t.Errorf("a secret is written in %s", text)
	}
}
