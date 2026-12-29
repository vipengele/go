package github_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"go.vipengele.org/github"
	"go.vipengele.org/httpclient"
)

type tagReader interface {
	LatestReleaseTag(ctx context.Context, owner, repo string) (tag, pageURL string, err error)
}

// tagClients returns a client of each type whose web pages a server answers with handler. The API URL
// is one nothing listens on, so that a request to the API fails the call.
func tagClients(t *testing.T, handler http.HandlerFunc, opts ...github.Option) (map[string]tagReader, string) {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	opts = append([]github.Option{github.WithWebURL(server.URL + "/"), github.WithAPIURL("http://127.0.0.1:1")}, opts...)

	reader, err := github.NewReadClient("tool", "", opts...)
	if err != nil {
		t.Fatal(err)
	}

	client, err := github.NewClient("tool", github.Token(""), opts...)
	if err != nil {
		t.Fatal(err)
	}

	return map[string]tagReader{"ReadClient": reader, "Client": client}, server.URL
}

// redirecting answers every request with status and, when it is not empty, location.
func redirecting(status int, location string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if location != "" {
			w.Header().Set("Location", location)
		}

		w.WriteHeader(status)
	}
}

func TestLatestReleaseTagReadsTheRedirect(t *testing.T) {
	const page = "/o/r/releases/tag/v1.2.3"

	tests := map[string]struct {
		status   int
		location string
		tag      string // empty when the answer is unexpected
		shown    string // the Location of the error, after the server URL when it starts with a slash
	}{
		"301":                     {301, page, "v1.2.3", ""},
		"302":                     {302, page, "v1.2.3", ""},
		"303":                     {303, page, "v1.2.3", ""},
		"307":                     {307, page, "v1.2.3", ""},
		"308":                     {308, page, "v1.2.3", ""},
		"another case":            {302, "/O/R/Releases/Tag/V1.2.3", "V1.2.3", ""},
		"a prefixed tag":          {302, "/o/r/releases/tag/source/update/v1.2.3", "source/update/v1.2.3", ""},
		"an escaped tag":          {302, "/o/r/releases/tag/source%2Fv1.2.3", "source/v1.2.3", ""},
		"a relative Location":     {302, "tag/v1.2.3", "v1.2.3", ""},
		"200":                     {200, page, "", page},
		"300":                     {300, page, "", page},
		"304":                     {304, page, "", page},
		"404":                     {404, "", "", ""},
		"429":                     {429, "", "", ""},
		"500":                     {500, "", "", ""},
		"no Location":             {302, "", "", ""},
		"200 with a bad Location": {200, "http://host/%zz", "", ""},
		"a renamed repository":    {301, "/o/renamed/releases/latest", "", "/o/renamed/releases/latest"},
		"a tag of another owner":  {302, "/x/r/releases/tag/v1.2.3", "", "/x/r/releases/tag/v1.2.3"},
		"an empty tag":            {302, "/o/r/releases/tag/", "", "/o/r/releases/tag/"},
		"the list of releases":    {302, "/o/r/releases", "", "/o/r/releases"},
		"a path below a prefix":   {302, "/x/o/r/releases/tag/v1.2.3", "", "/x/o/r/releases/tag/v1.2.3"},
		"a login page with query": {302, "/login?return_to=secret#f", "", "/login?return_to=secret#f"},
		"userinfo":                {302, "https://u:p@other.example/login", "", "https://u:p@other.example/login"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			clients, server := tagClients(t, redirecting(tt.status, tt.location))

			for kind, client := range clients {
				tag, pageURL, err := client.LatestReleaseTag(t.Context(), "o", "r")

				if tt.tag != "" {
					base, parseErr := url.Parse(server + "/o/r/releases/latest")
					if parseErr != nil {
						t.Fatal(parseErr)
					}

					want, parseErr := base.Parse(tt.location)
					if parseErr != nil {
						t.Fatal(parseErr)
					}

					if err != nil || tag != tt.tag || pageURL != want.String() {
						t.Errorf("%s: = %q, %q, %v, want %q, %q", kind, tag, pageURL, err, tt.tag, want)
					}

					continue
				}

				shown := tt.shown
				if strings.HasPrefix(shown, "/") {
					shown = server + shown
				}

				var unexpected *github.UnexpectedRedirectError

				want := github.UnexpectedRedirectError{Path: "/o/r/releases/latest", StatusCode: tt.status, Location: shown}
				if tag != "" || pageURL != "" || !errors.As(err, &unexpected) || *unexpected != want {
					t.Errorf("%s: = %q, %q, %v, want %+v", kind, tag, pageURL, err, want)
				}

				answer := fmt.Sprintf("status %d to %s", tt.status, shown)
				if shown == "" {
					answer = fmt.Sprintf("status %d with no usable Location", tt.status)
				}

				if text := "github: GET /o/r/releases/latest: unexpected answer: " + answer; err == nil || err.Error() != text {
					t.Errorf("%s: error = %v, want %q", kind, err, text)
				}
			}
		})
	}
}

func TestLatestReleaseTagReturnsAPageOnTheWebOrigin(t *testing.T) {
	clients, server := tagClients(t, redirecting(http.StatusFound, "ftp://u:p@other.example/o/r/releases/tag/source%2Fv1?q=1#f"))

	for kind, client := range clients {
		tag, pageURL, err := client.LatestReleaseTag(t.Context(), "o", "r")

		if want := server + "/o/r/releases/tag/source%2Fv1"; err != nil || tag != "source/v1" || pageURL != want {
			t.Errorf("%s: = %q, %q, %v, want %q, %q", kind, tag, pageURL, err, "source/v1", want)
		}
	}
}

func TestLatestReleaseTagSendsOneEscapedGET(t *testing.T) {
	var requests []string

	clients, _ := tagClients(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.EscapedPath()+" "+r.UserAgent())

		w.Header().Set("Location", "tag/v1.0.0")
		w.WriteHeader(http.StatusFound)
	})

	for name, client := range clients {
		requests = nil

		if tag, _, err := client.LatestReleaseTag(t.Context(), "o?", "r#"); err != nil || tag != "v1.0.0" {
			t.Errorf("%s: = %q, %v", name, tag, err)
		}

		if want := "GET /o%3F/r%23/releases/latest tool"; len(requests) != 1 || requests[0] != want {
			t.Errorf("%s sent %q, want %q", name, requests, want)
		}
	}
}

// authorizing adds an Authorization header to every request it sees.
type authorizing struct{}

func (authorizing) Filter(string) (httpclient.Filter, error) {
	return httpclient.NewFilter("authorizing", httpclient.OrderAuth, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			req = req.Clone(req.Context())
			req.Header.Set("Authorization", "Bearer secret")

			return next.RoundTrip(req)
		})
	}), nil
}

func TestNoCredentialReachesTheWebHost(t *testing.T) {
	var headers []http.Header

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers = append(headers, r.Header)

		w.Header().Set("Location", "/o/r/releases/tag/v1.0.0")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(server.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	jar.SetCookies(serverURL, []*http.Cookie{{Name: "session", Value: "secret"}})

	// The API and the web share an origin, which a credential bound to the API serves.
	client, err := github.NewClient("tool", authorizing{}, github.WithAPIURL(server.URL), github.WithWebURL(server.URL),
		github.WithHTTPClient(&http.Client{Jar: jar}))
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := client.LatestReleaseTag(t.Context(), "o", "r"); err != nil {
		t.Fatal(err)
	}

	if len(headers) != 1 || headers[0].Get("Authorization") != "" || headers[0].Get("Cookie") != "" {
		t.Errorf("the web host received %v, want one request without credentials", headers)
	}
}

func TestAFailedWebRequestIsNotAnUnexpectedRedirect(t *testing.T) {
	tests := map[string]struct {
		location string
		opts     []github.Option
	}{
		"no answer": {"tag/v1", []github.Option{github.WithWebURL("http://127.0.0.1:1")}},
		"a redirect whose Location does not parse": {"http://host/%zz", nil},
	}

	for test, tt := range tests {
		t.Run(test, func(t *testing.T) {
			clients, _ := tagClients(t, redirecting(http.StatusFound, tt.location), tt.opts...)

			for name, client := range clients {
				var unexpected *github.UnexpectedRedirectError
				if _, _, err := client.LatestReleaseTag(t.Context(), "o", "r"); err == nil || errors.As(err, &unexpected) {
					t.Errorf("%s: error = %v, want a transport error", name, err)
				}
			}
		})
	}
}

// recording answers every request with a redirect to a release tag and records its URL.
type recording struct{ urls []string }

func (r *recording) RoundTrip(req *http.Request) (*http.Response, error) {
	r.urls = append(r.urls, req.URL.String())

	header := http.Header{"Location": {"tag/v1.0.0"}}

	return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody, Request: req}, nil
}

// requestless answers every request with a redirect to location, in a response that names no request.
type requestless struct{ location string }

func (r requestless) RoundTrip(*http.Request) (*http.Response, error) {
	header := http.Header{"Location": {r.location}}

	return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody}, nil
}

func TestLatestReleaseTagNeedsNoRequestOnTheResponse(t *testing.T) {
	const want = "https://github.com/o/r/releases/tag/v1.0.0"

	for name, location := range map[string]string{"an absolute Location": want, "a relative Location": "tag/v1.0.0"} {
		t.Run(name, func(t *testing.T) {
			client, err := github.NewReadClient("tool", "",
				github.WithHTTPClient(&http.Client{Transport: requestless{location}}))
			if err != nil {
				t.Fatal(err)
			}

			tag, pageURL, err := client.LatestReleaseTag(t.Context(), "o", "r")
			if tag != "v1.0.0" || pageURL != want || err != nil {
				t.Errorf("LatestReleaseTag() = %q, %q, %v, want %q, %q", tag, pageURL, err, "v1.0.0", want)
			}
		})
	}
}

func TestAnotherAPIURLWithoutAWebURLSendsNoWebRequest(t *testing.T) {
	transport := &recording{}

	client, err := github.NewReadClient("tool", "",
		github.WithAPIURL("https://github.example.com/api/v3"),
		github.WithWebURL(""),
		github.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}

	tag, pageURL, err := client.LatestReleaseTag(t.Context(), "o", "r")
	if tag != "" || pageURL != "" || err == nil || !strings.Contains(err.Error(), "WithWebURL") {
		t.Errorf("LatestReleaseTag() = %q, %q, %v, want an error naming WithWebURL", tag, pageURL, err)
	}

	if len(transport.urls) != 0 {
		t.Errorf("sent %q, want nothing", transport.urls)
	}
}

func TestTheDefaultAPIURLNeedsNoWebURL(t *testing.T) {
	transport := &recording{}

	client, err := github.NewReadClient("tool", "",
		github.WithAPIURL("https://api.github.com/"),
		github.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := client.LatestReleaseTag(t.Context(), "o", "r"); err != nil {
		t.Fatal(err)
	}

	if want := "https://github.com/o/r/releases/latest"; len(transport.urls) != 1 || transport.urls[0] != want {
		t.Errorf("sent %q, want %q", transport.urls, want)
	}
}

func TestAWebURLThatNamesNoOriginIsRefused(t *testing.T) {
	for _, webURL := range []string{"/", "github.com"} {
		if _, err := github.NewReadClient("tool", "", github.WithWebURL(webURL)); err == nil {
			t.Errorf("NewReadClient() built a client with the web URL %q", webURL)
		}
	}
}
