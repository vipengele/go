package app

import (
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/github"
	"go.vipengele.org/httpclient"
)

const listLine = "GET /app/installations"

func TestInstallationsReadsEveryPage(t *testing.T) {
	key := newKey(t)
	s := newAPI(t, map[string]http.HandlerFunc{listLine: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", `<https://api.github.com/app/installations?page=2>; rel="next"`)
			answer(200, `[{"id":7,"account":{"id":1,"login":"o","type":"User"},"suspended_at":null}]`)(w, r)

			return
		}

		// An enterprise account has a slug and neither login nor type.
		answer(200, `[{"id":8,"account":{"id":2,"slug":"e"},"suspended_at":"2026-01-02T04:04:05Z"}]`)(w, r)
	}})

	got, err := newApp(t, key, s.URL).Installations(t.Context(), github.ListOptions{PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}

	want := []InstallationInfo{
		{ID: 7, Account: github.Actor{ID: 1, Login: "o", Type: "User"}},
		{ID: 8, Account: github.Actor{ID: 2}, SuspendedAt: time.Date(2026, 1, 2, 4, 4, 5, 0, time.UTC)},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Installations() = %+v, want %+v", got, want)
	}

	claimsOf(t, &key.PublicKey, s.requests[0].jwt)
}

func TestAnInstallationWithoutAReadableIDIsAnError(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"id":0}`, `{"id":"x"}`} {
		s := newAPI(t, map[string]http.HandlerFunc{
			listLine:   answer(200, `[{"id":7},`+body+`]`),
			lookupLine: answer(200, body),
		})
		a := newApp(t, newKey(t), s.URL)

		if got, err := a.Installations(t.Context(), github.ListOptions{}); err == nil || got != nil {
			t.Errorf("%s: Installations() = %+v, %v, want an error", body, got, err)
		}

		if got, err := a.RepositoryInstallation(t.Context(), "o", "r"); err == nil || got != nil {
			t.Errorf("%s: RepositoryInstallation() = %+v, %v, want an error", body, got, err)
		}
	}
}

func TestRepositoryInstallationSaysWhenItIsSuspended(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{lookupLine: answer(200,
		`{"id":7,"account":{"id":1,"login":"o","type":"Organization"},"suspended_at":"2026-01-02T04:04:05Z"}`)})

	got, err := newApp(t, newKey(t), s.URL).RepositoryInstallation(t.Context(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}

	want := InstallationInfo{
		ID:          7,
		Account:     github.Actor{ID: 1, Login: "o", Type: "Organization"},
		SuspendedAt: time.Date(2026, 1, 2, 4, 4, 5, 0, time.UTC),
	}
	if *got != want {
		t.Errorf("RepositoryInstallation() = %+v, want %+v", *got, want)
	}
}

func TestRepositoryInstallationOfARepositoryWithoutTheAppIsErrNotInstalled(t *testing.T) {
	s := newAPI(t, map[string]http.HandlerFunc{lookupLine: answer(404, `{"message":"Not Found"}`)})

	got, err := newApp(t, newKey(t), s.URL).RepositoryInstallation(t.Context(), "o", "r")
	if got != nil || !errors.Is(err, ErrNotInstalled) || !errors.Is(err, github.ErrNotFound) {
		t.Errorf("RepositoryInstallation() = %+v, %v", got, err)
	}
}

func TestRepositoryInstallationRefusesWhatIsNoName(t *testing.T) {
	s := newAPI(t, nil)
	a := newApp(t, newKey(t), s.URL)

	for _, names := range [][2]string{{"", "r"}, {"o", ".."}, {"o/x", "r"}} {
		if _, err := a.RepositoryInstallation(t.Context(), names[0], names[1]); !isA[*httpclient.ConfigError](err) {
			t.Errorf("%q: err = %v, want a *httpclient.ConfigError", names, err)
		}
	}
}

func TestInstallationPathOfWhatIsNoNameIsEmpty(t *testing.T) {
	for _, names := range [][2]string{{"..", "r"}, {"o", ".."}} {
		if path, err := installationPath(names[0], names[1]); path != "" || err == nil {
			t.Errorf("installationPath(%q, %q) = %q, %v, want an error and no path", names[0], names[1], path, err)
		}
	}
}

func TestTheReadsOfInstallationsWaitUnderTheCallersCeiling(t *testing.T) {
	limitedOnce := func(body string) http.HandlerFunc {
		var limited sync.Once

		return func(w http.ResponseWriter, r *http.Request) {
			handler := answer(200, body)

			limited.Do(func() {
				w.Header().Set("Retry-After", "0")

				handler = answer(429, "")
			})
			handler(w, r)
		}
	}

	s := newAPI(t, map[string]http.HandlerFunc{
		lookupLine: limitedOnce(`{"id":7}`),
		listLine:   limitedOnce(`[{"id":7}]`),
	})
	a := newApp(t, newKey(t), s.URL)

	if _, err := a.RepositoryInstallation(t.Context(), "o", "r"); err != nil {
		t.Error(err)
	}

	if _, err := a.Installations(t.Context(), github.ListOptions{}); err != nil {
		t.Error(err)
	}
}
