package github

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/github/internal/rest"
	"go.vipengele.org/httpclient"
)

// get sends a GET of path below apiURL with token, through own.
func anonymousGet(t *testing.T, token Token, apiURL, path string, own *http.Client) error {
	t.Helper()

	c, err := NewReadClient("tool", token, WithAPIURL(apiURL), WithHTTPClient(own), WithLogger(logging.Discard()))
	if err != nil {
		t.Fatal(err)
	}

	_, err = c.rest.Read(t.Context(), rest.Request{Method: http.MethodGet, Path: path})

	return err
}

// callersClient returns a caller's own client, which trusts the servers of httptest and would follow
// every redirect.
func callersClient() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
	}
}

func TestATokenStaysOnTheAPIOrigin(t *testing.T) {
	var reached atomic.Int32

	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	t.Cleanup(other.Close)

	otherURL, err := url.Parse(other.URL)
	if err != nil {
		t.Fatal(err)
	}

	for name, location := range map[string]func(apiHost string) string{
		"another host":            func(string) string { return "https://localhost:" + otherURL.Port() + "/y" },
		"another port":            func(string) string { return other.URL + "/y" },
		"the same host over http": func(apiHost string) string { return "http://" + apiHost + "/y" },
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32

			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)

				if got := r.Header.Get("Authorization"); got != "Bearer "+secret {
					t.Errorf("Authorization = %q", got)
				}

				w.Header().Set("Location", location(r.Host))
				w.WriteHeader(http.StatusFound)
			}))
			t.Cleanup(api.Close)

			err := anonymousGet(t, secret, api.URL, "/x", callersClient())

			var (
				host   *httpclient.RedirectHostError
				scheme *httpclient.RedirectSchemeError
			)

			if !errors.As(err, &host) && !errors.As(err, &scheme) {
				t.Errorf("err = %v", err)
			}

			assertNoToken(t, err)

			if got := requests.Load(); got != 1 {
				t.Errorf("the API got %d requests, want 1", got)
			}
		})
	}

	if got := reached.Load(); got != 0 {
		t.Errorf("the other origin got %d requests", got)
	}
}

func TestARedirectInsideTheOriginKeepsTheToken(t *testing.T) {
	var got []string

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+" "+r.Header.Get("Authorization"))

		if r.URL.Path == "/x" {
			http.Redirect(w, r, "/y", http.StatusFound)
		}
	}))
	t.Cleanup(api.Close)

	if err := anonymousGet(t, secret, api.URL, "/x", callersClient()); err != nil {
		t.Fatal(err)
	}

	if want := []string{"/x Bearer " + secret, "/y Bearer " + secret}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("requests = %q, want %q", got, want)
	}
}

func TestA401RejectsATokenAndNotAnAnonymousRequest(t *testing.T) {
	for _, token := range []Token{secret, ""} {
		var headers []http.Header

		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			headers = append(headers, r.Header.Clone())

			w.WriteHeader(http.StatusUnauthorized)
		}))

		err := anonymousGet(t, token, api.URL, "/x", callersClient())
		api.Close()

		var (
			rejected *TokenRejectedError
			status   *StatusError
		)

		if errors.As(err, &rejected) != (token != "") || !errors.As(err, &status) || status.StatusCode != http.StatusUnauthorized {
			t.Errorf("with a token %t: err = %T %v", token != "", err, err)
		}

		assertNoToken(t, err)

		if len(headers) != 1 {
			t.Fatalf("with a token %t: %d requests, want 1", token != "", len(headers))
		}

		if _, sent := headers[0]["Authorization"]; sent != (token != "") {
			t.Errorf("with a token %t: Authorization sent = %t", token != "", sent)
		}
	}
}

// The transport of net/http refuses a header that holds a line break, which a token read from a file
// can end in.
func TestATokenThatIsNoHeaderValueIsNotQuoted(t *testing.T) {
	c, err := NewClient("tool", Token(secret+"\n"), WithAPIURL("http://127.0.0.1:0"), WithLogger(logging.Discard()))
	if err != nil {
		t.Fatal(err)
	}

	// A write is not sent again, so the test waits for no backoff.
	_, err = c.writes.rest.Write(t.Context(), rest.Request{Method: http.MethodPost, Path: "/x"})
	if err == nil || !strings.Contains(err.Error(), "invalid header field") {
		t.Fatalf("err = %v, want the header refused", err)
	}

	assertNoToken(t, err)
}

func TestAClientOrFilterThatIsFormattedHoldsNoToken(t *testing.T) {
	filter, err := Token(secret).Filter("https://api.github.com")
	if err != nil {
		t.Fatal(err)
	}

	client, err := NewClient("tool", Token(secret))
	if err != nil {
		t.Fatal(err)
	}

	for _, value := range []any{filter, client, *client, client.reads.rest, client.writes.rest} {
		assertNoToken(t, value)
	}
}

// assertNoToken fails when a verb writes the token held by value.
func assertNoToken(t *testing.T, value any) {
	t.Helper()

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		text := fmt.Sprintf(verb, value)
		if strings.Contains(text, secret) || strings.Contains(text, fmt.Sprintf("%x", secret)) {
			t.Errorf("%s writes the token: %s", verb, text)
		}
	}
}
