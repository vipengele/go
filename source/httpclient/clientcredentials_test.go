package httpclient

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
)

const (
	ccEndpoint = "https://auth.test/oauth/token?tenant=t1#frag"
	ccRedacted = "https://auth.test/oauth/token"
	ccID       = "client id&1"
	ccSecret   = "s3cr3t:/+value"
	ccToken    = "tok-abc123"
)

// newCCSource returns a client-credentials source on a scripted Transport and a manual clock at
// retryStart.
func newCCSource(t *testing.T, opts []ClientCredentialsOption, steps ...httpclienttest.Step) (TokenSource, *httpclienttest.Transport) {
	t.Helper()

	tr := httpclienttest.New(t, steps...)
	opts = append([]ClientCredentialsOption{
		WithClientCredentialsTransport(tr),
		WithClientCredentialsClock(clocktest.New(retryStart())),
	}, opts...)

	src, err := ClientCredentials(ccEndpoint, ccID, ccSecret, opts...)
	if err != nil {
		t.Fatal(err)
	}

	return src, tr
}

// parseForm parses a recorded request body as a form.
func parseForm(t *testing.T, body []byte) url.Values {
	t.Helper()

	form, err := url.ParseQuery(string(body))
	if err != nil {
		t.Fatal(err)
	}

	return form
}

// assertNoLeak fails when err's text holds the secret, the access token, the encoded credentials
// or any recorded request body.
func assertNoLeak(t *testing.T, err error, tr *httpclienttest.Transport) {
	t.Helper()

	text := err.Error()
	encoded := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(ccID) + ":" + url.QueryEscape(ccSecret)))

	for _, s := range []string{ccSecret, url.QueryEscape(ccSecret), ccToken, encoded, "tenant", "frag"} {
		if strings.Contains(text, s) {
			t.Errorf("error %q contains %q", text, s)
		}
	}

	for _, b := range tr.Bodies() {
		if len(b) > 0 && strings.Contains(text, string(b)) {
			t.Errorf("error %q contains the request body", text)
		}
	}
}

func TestClientCredentialsBasicSendsTheCredentialsInTheHeader(t *testing.T) {
	t.Parallel()

	src, tr := newCCSource(t, nil, httpclienttest.Respond(200, `{"access_token":"`+ccToken+`","token_type":"Bearer"}`))

	if _, err := src.Token(t.Context()); err != nil {
		t.Fatal(err)
	}

	req := tr.Requests()[0]
	if req.Method != http.MethodPost || req.URL.String() != "https://auth.test/oauth/token?tenant=t1#frag" {
		t.Errorf("request = %s %s", req.Method, req.URL)
	}

	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("client+id%261:s3cr3t%3A%2F%2Bvalue"))
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}

	if got := req.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q", got)
	}

	if got := req.Header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q", got)
	}

	form := parseForm(t, tr.Bodies()[0])
	if len(form) != 1 || form.Get("grant_type") != "client_credentials" {
		t.Errorf("form = %v, want only grant_type=client_credentials", form)
	}
}

func TestClientCredentialsBodySendsTheCredentialsInTheForm(t *testing.T) {
	t.Parallel()

	src, tr := newCCSource(t, []ClientCredentialsOption{
		WithClientCredentialsAuthStyle(AuthBody),
		WithClientCredentialsScopes("read", "write:all"),
	}, httpclienttest.Respond(200, `{"access_token":"`+ccToken+`","token_type":"bearer"}`))

	if _, err := src.Token(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := tr.Requests()[0].Header.Get("Authorization"); got != "" {
		t.Errorf("Authorization = %q, want none", got)
	}

	form := parseForm(t, tr.Bodies()[0])
	want := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {ccID},
		"client_secret": {ccSecret},
		"scope":         {"read write:all"},
	}

	if form.Encode() != want.Encode() {
		t.Errorf("form = %v, want %v", form, want)
	}
}

func TestClientCredentialsTokenExpiry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want time.Time
	}{
		{"without expires_in", `{"access_token":"` + ccToken + `","token_type":"Bearer"}`, time.Time{}},
		{"with expires_in", `{"access_token":"` + ccToken + `","token_type":"Bearer","expires_in":3600}`, retryStart().Add(time.Hour)},
		{"with a numeric string", `{"access_token":"` + ccToken + `","token_type":"Bearer","expires_in":"60"}`, retryStart().Add(time.Minute)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src, _ := newCCSource(t, nil, httpclienttest.Respond(200, tc.body))

			tok, err := src.Token(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if tok.AccessToken != ccToken || !tok.Expiry.Equal(tc.want) {
				t.Errorf("Token = %+v, want %s expiring %v", tok, ccToken, tc.want)
			}
		})
	}
}

func TestClientCredentialsRefusal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{"400 invalid_client", 400, `{"error":"invalid_client","error_description":"bad ` + ccSecret + `"}`, "invalid_client"},
		{"401 with a code", 401, `{"error":"unauthorized_client"}`, "unauthorized_client"},
		{"401 without a code", 401, `not json ` + ccToken, ""},
		{"a code that is not a token", 400, `{"error":"invalid client ` + ccToken + `"}`, ""},
		{"a code that is too long", 400, `{"error":"` + strings.Repeat("a", 65) + `"}`, ""},
		{"a code outside RFC 6749", 400, `{"error":"server1"}`, ""},
		{"invalid_scope", 400, `{"error":"invalid_scope"}`, "invalid_scope"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src, tr := newCCSource(t, nil, httpclienttest.Respond(tc.status, tc.body))

			_, err := src.Token(t.Context())

			var refused *TokenRefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("err = %v, want a *TokenRefusedError", err)
			}

			if refused.Endpoint != ccRedacted || refused.StatusCode != tc.status || refused.Code != tc.code {
				t.Errorf("err = %+v, want endpoint %s, status %d, code %q", refused, ccRedacted, tc.status, tc.code)
			}

			assertNoLeak(t, err, tr)
		})
	}
}

func TestClientCredentialsEndpointFailure(t *testing.T) {
	t.Parallel()

	tooLarge := `{"access_token":"` + ccToken + `","token_type":"Bearer","pad":"` + strings.Repeat("x", maxTokenResponseBytes) + `"}`

	tests := []struct {
		name   string
		step   httpclienttest.Step
		status int
	}{
		{"500", httpclienttest.Respond(500, `{"error":"server_error","token":"`+ccToken+`"}`), 500},
		{"another status", httpclienttest.Respond(302, ""), 302},
		{"a transport failure", httpclienttest.Fail(&url.Error{Op: "Post", URL: ccEndpoint, Err: errors.New("connection refused")}), 0},
		{"a response over the cap", httpclienttest.Respond(200, tooLarge), 200},
		{"expires_in zero", httpclienttest.Respond(200, `{"access_token":"`+ccToken+`","token_type":"Bearer","expires_in":0}`), 200},
		{"expires_in negative", httpclienttest.Respond(200, `{"access_token":"`+ccToken+`","token_type":"Bearer","expires_in":-5}`), 200},
		{"a malformed body", httpclienttest.Respond(200, `{"access_token":"`+ccToken+`",`), 200},
		{"a body of the wrong types", httpclienttest.Respond(200, `{"access_token":12345,"token_type":"Bearer"}`), 200},
		{"a missing access_token", httpclienttest.Respond(200, `{"token_type":"Bearer"}`), 200},
		{"a non-bearer token_type", httpclienttest.Respond(200, `{"access_token":"`+ccToken+`","token_type":"mac"}`), 200},
		{"an access_token with a control character", httpclienttest.Respond(200, `{"access_token":"a\nb","token_type":"Bearer"}`), 200},
		{"expires_in null", httpclienttest.Respond(200, `{"access_token":"`+ccToken+`","token_type":"Bearer","expires_in":null}`), 200},
		{"a 101", httpclienttest.Respond(101, ""), 101},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src, tr := newCCSource(t, nil, tc.step)

			_, err := src.Token(t.Context())

			var failed *TokenEndpointError
			if !errors.As(err, &failed) {
				t.Fatalf("err = %v, want a *TokenEndpointError", err)
			}

			if failed.Endpoint != ccRedacted || failed.StatusCode != tc.status || failed.Err == nil {
				t.Errorf("err = %+v, want endpoint %s, status %d and a cause", failed, ccRedacted, tc.status)
			}

			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				t.Errorf("err = %v still wraps a *url.Error", err)
			}

			assertNoLeak(t, err, tr)
		})
	}
}

func TestClientCredentialsResponseOverTheCapIsTooLarge(t *testing.T) {
	t.Parallel()

	src, _ := newCCSource(t, nil, httpclienttest.Respond(200, strings.Repeat(" ", maxTokenResponseBytes+1)))

	_, err := src.Token(t.Context())

	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != maxTokenResponseBytes {
		t.Fatalf("err = %v, want a *ResponseTooLargeError of %d", err, maxTokenResponseBytes)
	}
}

func TestClientCredentialsEndedContextMatchesItsError(t *testing.T) {
	t.Parallel()

	src, _ := newCCSource(t, nil)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := src.Token(ctx)

	var failed *TokenEndpointError
	if !errors.As(err, &failed) || failed.StatusCode != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a *TokenEndpointError matching context.Canceled", err)
	}
}

func TestClientCredentialsDeadlineMatchesItsError(t *testing.T) {
	t.Parallel()

	tr := TransportFunc(func(*http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: ccEndpoint, Err: context.DeadlineExceeded}
	})

	src, err := ClientCredentials(ccEndpoint, ccID, ccSecret, WithClientCredentialsTransport(tr))
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Token(t.Context())

	var timeout interface{ Timeout() bool }
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("err = %v, want a timeout matching context.DeadlineExceeded", err)
	}
}

// assertNotInChain fails when the text of err or of any error it wraps holds s.
func assertNotInChain(t *testing.T, err error, s string) {
	t.Helper()

	queue := []error{err}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]

		if strings.Contains(next.Error(), s) {
			t.Errorf("error %q contains %q", next, s)
		}

		switch u := next.(type) {
		case interface{ Unwrap() error }:
			if w := u.Unwrap(); w != nil {
				queue = append(queue, w)
			}
		case interface{ Unwrap() []error }:
			queue = append(queue, u.Unwrap()...)
		}
	}
}

func TestClientCredentialsTransportErrorTextIsNotKept(t *testing.T) {
	t.Parallel()

	header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("leaked-credential"))
	tr := TransportFunc(func(*http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: ccEndpoint, Err: errors.New("proxy said: " + header)}
	})

	src, err := ClientCredentials(ccEndpoint, ccID, ccSecret, WithClientCredentialsTransport(tr))
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Token(t.Context())

	var failed *TokenEndpointError
	if !errors.As(err, &failed) || failed.StatusCode != 0 {
		t.Fatalf("err = %v, want a *TokenEndpointError with no status", err)
	}

	assertNotInChain(t, err, header)
	assertNotInChain(t, err, "leaked-credential")
}

func TestClientCredentialsRefusedRedirectLocationIsNotKept(t *testing.T) {
	t.Parallel()

	const secretPath = "/callback/s3cretPathToken"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://other.test"+secretPath)
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	src, err := ClientCredentials(srv.URL+"/token", ccID, ccSecret)
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Token(t.Context())

	var failed *TokenEndpointError
	if !errors.As(err, &failed) || failed.StatusCode != 0 {
		t.Fatalf("err = %v, want a *TokenEndpointError of the refused redirect", err)
	}

	assertNotInChain(t, err, "s3cretPathToken")
	assertNotInChain(t, err, "other.test")
}

func TestClientCredentialsBodyIsNotReplayedOnARedirect(t *testing.T) {
	t.Parallel()

	var reached atomic.Int32

	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached.Add(1)
	}))
	t.Cleanup(target.Close)

	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/token")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(endpoint.Close)

	src, err := ClientCredentials(endpoint.URL+"/token", ccID, ccSecret,
		WithClientCredentialsAuthStyle(AuthBody),
		WithClientCredentialsTransport(NewClientEngine(&http.Client{})))
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Token(t.Context())

	var failed *TokenEndpointError
	if !errors.As(err, &failed) || failed.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v, want a *TokenEndpointError of status 307", err)
	}

	if n := reached.Load(); n != 0 {
		t.Errorf("the redirect target received %d requests, want none", n)
	}
}

// blockingBody is a body whose Read blocks until Close, like an upgraded connection's.
type blockingBody struct {
	closed chan struct{}
	once   sync.Once
}

func (b *blockingBody) Read([]byte) (int, error) {
	<-b.closed

	return 0, io.EOF
}

func (b *blockingBody) Close() error {
	b.once.Do(func() { close(b.closed) })

	return nil
}

// readRecordingBody records whether it was read.
type readRecordingBody struct {
	read atomic.Bool
}

func (b *readRecordingBody) Read([]byte) (int, error) {
	b.read.Store(true)

	return 0, io.EOF
}

func (b *readRecordingBody) Close() error { return nil }

func TestClientCredentialsSwitchingProtocolsReturnsWithoutReading(t *testing.T) {
	t.Parallel()

	src, err := ClientCredentials(ccEndpoint, ccID, ccSecret,
		WithClientCredentialsTransport(switchingProtocols(&blockingBody{closed: make(chan struct{})})))
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() {
		_, err := src.Token(t.Context())
		done <- err
	}()

	select {
	case err := <-done:
		var failed *TokenEndpointError
		if !errors.As(err, &failed) || failed.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("err = %v, want a *TokenEndpointError of status 101", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Token blocked reading the body of a 101")
	}
}

func TestClientCredentialsUnexpectedStatusBodyIsNotRead(t *testing.T) {
	t.Parallel()

	body := &readRecordingBody{}
	tr := TransportFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: body, Request: req}, nil
	})

	src, err := ClientCredentials(ccEndpoint, ccID, ccSecret, WithClientCredentialsTransport(tr))
	if err != nil {
		t.Fatal(err)
	}

	_, err = src.Token(t.Context())

	var failed *TokenEndpointError
	if !errors.As(err, &failed) || failed.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want a *TokenEndpointError of status 503", err)
	}

	if body.read.Load() {
		t.Error("the body of a 503 was read")
	}
}

func TestClientCredentialsConfigErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		endpoint string
		id       string
		opts     []ClientCredentialsOption
		field    string
	}{
		{"an empty endpoint", "", ccID, nil, "Endpoint"},
		{"an unparsable endpoint", "https://auth.test/%zz", ccID, nil, "Endpoint"},
		{"a relative endpoint", "/oauth/token", ccID, nil, "Endpoint"},
		{"a non-http scheme", "ftp://auth.test/token", ccID, nil, "Endpoint"},
		{"no host", "https:///token", ccID, nil, "Endpoint"},
		{"userinfo", "https://user:pass@auth.test/token", ccID, nil, "Endpoint"},
		{"an empty client id", ccEndpoint, "", nil, "ClientID"},
		{"a nil transport", ccEndpoint, ccID, []ClientCredentialsOption{WithClientCredentialsTransport(nil)}, "Transport"},
		{"a nil clock", ccEndpoint, ccID, []ClientCredentialsOption{WithClientCredentialsClock(nil)}, "Clock"},
		{"an unknown auth style", ccEndpoint, ccID, []ClientCredentialsOption{WithClientCredentialsAuthStyle(ClientAuthStyle(7))}, "AuthStyle"},
		{"an empty scope", ccEndpoint, ccID, []ClientCredentialsOption{WithClientCredentialsScopes("read", "")}, "Scopes"},
		{"a scope with a space", ccEndpoint, ccID, []ClientCredentialsOption{WithClientCredentialsScopes("read write")}, "Scopes"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src, err := ClientCredentials(tc.endpoint, tc.id, ccSecret, tc.opts...)

			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) || cfgErr.Field != tc.field || src != nil {
				t.Fatalf("ClientCredentials = %v, %v; want a *ConfigError for %s", src, err, tc.field)
			}

			if strings.Contains(err.Error(), ccSecret) {
				t.Errorf("error %q contains the secret", err)
			}
		})
	}
}

func TestClientCredentialsDefaultsBuildASource(t *testing.T) {
	t.Parallel()

	src, err := ClientCredentials("http://auth.test/token", ccID, "")
	if err != nil || src == nil {
		t.Fatalf("ClientCredentials = %v, %v; want a source", src, err)
	}
}
