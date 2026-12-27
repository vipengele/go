package rest

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"go.vipengele.org/httpclient"
	"go.vipengele.org/httpclient/httpclienttest"
)

// redirectClients returns the default client and one over a caller's own http.Client that allows
// every redirect.
func redirectClients(t *testing.T, apiURL string) map[string]*Client {
	t.Helper()

	allow := func(*http.Request, []*http.Request) error { return nil }

	return map[string]*Client{
		"default":  newClient(t, apiURL),
		"caller's": newClient(t, apiURL, WithHTTPClient(&http.Client{CheckRedirect: allow})),
	}
}

func TestRedirectOffTheOriginIsRefused(t *testing.T) {
	other := newServer(t, answer(200, `{}`))

	for name, location := range map[string]func(api *url.URL) string{
		"scheme": func(api *url.URL) string { return "https://" + api.Host + "/y" },
		"host":   func(api *url.URL) string { return "http://localhost:" + api.Port() + "/y" },
		"port":   func(*url.URL) string { return other.URL + "/y" },
	} {
		s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", location(&url.URL{Host: r.Host})+"?token=signed")
			w.WriteHeader(http.StatusTemporaryRedirect)
		})

		for kind, c := range redirectClients(t, s.URL) {
			t.Run(name+" with the "+kind+" client", func(t *testing.T) {
				before := len(s.received())

				_, err := c.Read(t.Context(), Request{Method: "POST", Path: "/x", Body: 1})

				var host *httpclient.RedirectHostError
				if !errors.As(err, &host) || !strings.HasSuffix(host.Location, "/y") {
					t.Fatalf("err = %v", err)
				}

				if strings.Contains(err.Error(), "signed") {
					t.Errorf("the error quotes the query of the Location: %v", err)
				}

				if got := len(s.received()) - before; got != 1 {
					t.Errorf("server got %d requests, want 1", got)
				}
			})
		}
	}

	if got := len(other.received()); got != 0 {
		t.Errorf("the other origin got %d requests", got)
	}
}

func TestRedirectWithinTheOriginIsFollowed(t *testing.T) {
	s := newServer(t,
		answer(307, "", "Location", "/y"), answer(200, `{}`),
		answer(307, "", "Location", "/y"), answer(200, `{}`))

	for kind, c := range redirectClients(t, s.URL) {
		t.Run(kind, func(t *testing.T) {
			if _, err := c.Write(t.Context(), Request{Method: "PATCH", Path: "/x", Body: 1}); err != nil {
				t.Fatal(err)
			}

			requests := s.received()
			last := requests[len(requests)-1]

			if last.method != "PATCH" || last.uri != "/y" || last.body != "1" || last.header.Get("Authorization") == "" {
				t.Errorf("redirected request = %+v", last)
			}
		})
	}
}

func TestDefaultPortIsTheSameOrigin(t *testing.T) {
	wire := httpclienttest.New(t,
		httpclienttest.Respond(302, "", httpclienttest.Header("Location", "https://API.example:443/y")),
		httpclienttest.Respond(200, `{}`))

	c := newClient(t, "https://api.example", WithHTTPClient(&http.Client{Transport: wire}))
	if _, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x"}); err != nil {
		t.Error(err)
	}
}

func TestRedirectLimit(t *testing.T) {
	s := newServer(t, answer(302, "", "Location", "/again"))

	for kind, c := range redirectClients(t, s.URL) {
		_, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x"})

		var limit *httpclient.RedirectLimitError
		if !errors.As(err, &limit) {
			t.Errorf("%s: err = %v", kind, err)
		}
	}
}

func TestRedirectThatChangesTheMethodIsNotFollowed(t *testing.T) {
	s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			answer(303, "", "Location", "/y")(w, r)
		} else {
			answer(429, "", "Retry-After", "0")(w, r)
		}
	})

	for kind, c := range redirectClients(t, s.URL) {
		before := len(s.received())

		_, err := c.Write(t.Context(), Request{Method: "POST", Path: "/x", Body: 1})

		var status *StatusError
		if got := len(s.received()) - before; !errors.As(err, &status) || status.StatusCode != 303 || got != 1 {
			t.Errorf("%s: err = %v after %d requests", kind, err, got)
		}
	}
}

func TestCallersCheckRedirect(t *testing.T) {
	refusal := errors.New("not there")
	asked := 0
	own := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		asked++

		return refusal
	}}

	s := newServer(t, answer(302, "", "Location", "/y"), answer(302, "", "Location", "http://localhost:1/y"))
	c := newClient(t, s.URL, WithHTTPClient(own))

	if _, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x"}); !errors.Is(err, refusal) || asked != 1 {
		t.Errorf("a redirect that stays: err = %v, asked %d times", err, asked)
	}

	if _, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x"}); err == nil || errors.Is(err, refusal) || asked != 1 {
		t.Errorf("a redirect that leaves: err = %v, asked %d times", err, asked)
	}

	if got := len(s.received()); got != 2 {
		t.Errorf("server got %d requests, want 2", got)
	}

	if own.Transport != nil || own.Jar != nil || own.Timeout != 0 || !errors.Is(own.CheckRedirect(nil, nil), refusal) {
		t.Error("the caller's client was modified")
	}
}
