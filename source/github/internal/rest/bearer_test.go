package rest

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"go.vipengele.org/httpclient"
)

// through sends req through a Bearer filter for apiURL and returns the request that leaves it, nil
// when none does.
func through(t *testing.T, apiURL string, secret func() (string, error), req *http.Request) (*http.Request, error) {
	t.Helper()

	filter, err := Bearer(apiURL, secret)
	if err != nil {
		t.Fatal(err)
	}

	var sent *http.Request

	resp, err := filter.Wrap(httpclient.TransportFunc(func(r *http.Request) (*http.Response, error) {
		sent = r

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})).RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}

	return sent, err
}

func fixed() (string, error) { return testToken, nil }

func TestBearerIsSentToTheOriginOnly(t *testing.T) {
	for _, tt := range []struct {
		name, apiURL, url string
		sent              bool
	}{
		{"same origin", "https://api.example", "https://api.example/x", true},
		{"API URL with a path", "https://api.example/api/v3", "https://api.example/x", true},
		{"scheme and host in another case", "https://api.example", "HTTPS://API.Example/x", true},
		{"default port named", "https://api.example", "https://api.example:443/x", true},
		{"default port named by the API URL", "http://api.example:80", "http://api.example/x", true},
		{"other host", "https://api.example", "https://other.example/x", false},
		{"subdomain", "https://api.example", "https://a.api.example/x", false},
		{"host as user", "https://api.example", "https://api.example@other.example/x", false},
		{"other port", "https://api.example:8443", "https://api.example:8444/x", false},
		{"other port than the default", "https://api.example", "https://api.example:8443/x", false},
		// The ports are equal, so only the scheme tells these apart.
		{"http on the same port", "https://api.example:8443", "http://api.example:8443/x", false},
		{"http on the port of https", "https://api.example", "http://api.example:443/x", false},
		{"http", "https://api.example", "http://api.example/x", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tt.url, nil)
			if err != nil {
				t.Fatal(err)
			}

			sent, err := through(t, tt.apiURL, fixed, req)
			if err != nil {
				t.Fatal(err)
			}

			want := ""
			if tt.sent {
				want = "Bearer " + testToken
			}

			if got := sent.Header.Get("Authorization"); got != want {
				t.Errorf("Authorization = %q, want %q", got, want)
			}

			if len(req.Header) != 0 {
				t.Errorf("the request was modified: %v", req.Header)
			}
		})
	}
}

func TestBearerAsksForTheSecretOfEachRequest(t *testing.T) {
	s := newServer(t, answer(200, `{}`))
	asked := 0

	filter, err := Bearer(s.URL, func() (string, error) {
		asked++

		return strconv.Itoa(asked), nil
	})
	if err != nil {
		t.Fatal(err)
	}

	c, err := New("test-agent", filter, WithAPIURL(s.URL))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"Bearer 1", "Bearer 2"} {
		if _, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x"}); err != nil {
			t.Fatal(err)
		}

		requests := s.received()
		if got := requests[len(requests)-1].header.Get("Authorization"); got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
	}
}

type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error {
	c.closed = true

	return nil
}

func TestBearerWithoutASecretSendsNothing(t *testing.T) {
	refusal := errors.New("cannot sign")
	body := &closeRecorder{Reader: strings.NewReader("1")}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.example/x", body)
	if err != nil {
		t.Fatal(err)
	}

	sent, err := through(t, "https://api.example", func() (string, error) { return "", refusal }, req)
	if !errors.Is(err, refusal) || sent != nil || !body.closed {
		t.Errorf("err = %v, sent = %v, body closed = %t", err, sent, body.closed)
	}
}

func TestBearerRefusesAnAPIURLThatDoesNotParse(t *testing.T) {
	_, err := Bearer("https://user:"+testToken+"@api.example:port", fixed)

	var config *httpclient.ConfigError
	if !errors.As(err, &config) || strings.Contains(err.Error(), testToken) {
		t.Errorf("err = %v", err)
	}
}
