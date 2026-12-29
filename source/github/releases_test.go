package github_test

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"go.vipengele.org/github"
)

const releaseJSON = `{"id":1,"tag_name":"v1.0.0","name":"One","body":"notes",
	"html_url":"https://github.com/o/r/releases/tag/v1.0.0","draft":true,"prerelease":true,
	"created_at":"2026-01-02T03:04:05Z","published_at":"2026-02-03T04:05:06Z",
	"assets":[{"id":2,"name":"tool.tgz","content_type":"application/gzip","size":3,
		"url":"https://api.github.com/repos/o/r/releases/assets/2",
		"browser_download_url":"https://github.com/o/r/releases/download/v1.0.0/tool.tgz"}]}`

func wantRelease() github.Release {
	return github.Release{
		ID: 1, TagName: "v1.0.0", Name: "One", Body: "notes",
		HTMLURL: "https://github.com/o/r/releases/tag/v1.0.0", Draft: true, Prerelease: true,
		CreatedAt:   time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		PublishedAt: time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC),
		Assets: []github.Asset{{
			ID: 2, Name: "tool.tgz", ContentType: "application/gzip", Size: 3,
			DownloadURL: "https://github.com/o/r/releases/download/v1.0.0/tool.tgz",
		}},
	}
}

type releaseReader interface {
	LatestRelease(ctx context.Context, owner, repo string) (*github.Release, error)
	ReleaseByTag(ctx context.Context, owner, repo, tag string) (*github.Release, error)
	Releases(ctx context.Context, owner, repo string, opts github.ListOptions) ([]github.Release, error)
	ReleasePages(ctx context.Context, owner, repo string, opts github.ListOptions) iter.Seq2[[]github.Release, error]
}

// releaseClients returns a client of each type for a server that answers with handler.
func releaseClients(t *testing.T, handler http.HandlerFunc) map[string]releaseReader {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	reader, err := github.NewReadClient("tool", "", github.WithAPIURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}

	client, err := github.NewClient("tool", github.Token(""), github.WithAPIURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}

	return map[string]releaseReader{"ReadClient": reader, "Client": client}
}

func TestReleasesAreDecoded(t *testing.T) {
	var paths []string

	clients := releaseClients(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.EscapedPath())

		body := releaseJSON
		if r.URL.Path == "/repos/o/r/releases" {
			body = "[" + body + "]"
		}

		_, _ = io.WriteString(w, body)
	})

	for name, client := range clients {
		t.Run(name, func(t *testing.T) {
			paths = nil
			want := wantRelease()

			for call, get := range map[string]func() (*github.Release, error){
				"LatestRelease": func() (*github.Release, error) { return client.LatestRelease(t.Context(), "o", "r") },
				"ReleaseByTag":  func() (*github.Release, error) { return client.ReleaseByTag(t.Context(), "o", "r", "v1.0.0") },
			} {
				if got, err := get(); err != nil || !reflect.DeepEqual(got, &want) {
					t.Errorf("%s() = %+v, %v, want %+v", call, got, err, want)
				}
			}

			got, err := client.Releases(t.Context(), "o", "r", github.ListOptions{})
			if err != nil || !reflect.DeepEqual(got, []github.Release{want}) {
				t.Errorf("Releases() = %+v, %v, want %+v", got, err, want)
			}

			slices.Sort(paths)

			wantPaths := []string{"GET /repos/o/r/releases", "GET /repos/o/r/releases/latest", "GET /repos/o/r/releases/tags/v1.0.0"}
			if !slices.Equal(paths, wantPaths) {
				t.Errorf("the requests are %v, want %v", paths, wantPaths)
			}
		})
	}
}

func TestTheSegmentsOfAReleasePathAreEscaped(t *testing.T) {
	var path string

	clients := releaseClients(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		_, _ = io.WriteString(w, releaseJSON)
	})

	for name, client := range clients {
		if _, err := client.ReleaseByTag(t.Context(), "o?", "r#", "source/github/v1.0.0"); err != nil {
			t.Fatal(err)
		}

		if want := "/repos/o%3F/r%23/releases/tags/source%2Fgithub%2Fv1.0.0"; path != want {
			t.Errorf("%s asked for %s, want %s", name, path, want)
		}
	}
}

func TestARepositoryWithNoReleaseIsNotFound(t *testing.T) {
	clients := releaseClients(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	})

	for name, client := range clients {
		if got, err := client.LatestRelease(t.Context(), "o", "r"); got != nil || !errors.Is(err, github.ErrNotFound) {
			t.Errorf("%s: LatestRelease() = %v, %v, want ErrNotFound", name, got, err)
		}
	}
}

func TestANullReleaseIsAnError(t *testing.T) {
	clients := releaseClients(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "null")
	})

	for name, client := range clients {
		if got, err := client.LatestRelease(t.Context(), "o", "r"); got != nil || err == nil {
			t.Errorf("%s: LatestRelease() = %v, %v, want an error", name, got, err)
		}

		if got, err := client.ReleaseByTag(t.Context(), "o", "r", "v1.0.0"); got != nil || err == nil {
			t.Errorf("%s: ReleaseByTag() = %v, %v, want an error", name, got, err)
		}
	}
}

// endlessReleases answers every request with a page that announces another, and counts them.
func endlessReleases(requests *int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		*requests++

		w.Header().Set("Link", `<https://elsewhere.example/x?page=9>; rel="next"`)
		_, _ = io.WriteString(w, "["+releaseJSON+"]")
	}
}

func TestReleasePagesReadsNoFurtherThanTheCallerDoes(t *testing.T) {
	var requests int

	for name, client := range releaseClients(t, endlessReleases(&requests)) {
		requests = 0

		for page, err := range client.ReleasePages(t.Context(), "o", "r", github.ListOptions{}) {
			if want := []github.Release{wantRelease()}; err != nil || !reflect.DeepEqual(page, want) {
				t.Errorf("%s: page = %+v, %v, want %+v", name, page, err, want)
			}

			break
		}

		if requests != 1 {
			t.Errorf("%s sent %d requests, want 1", name, requests)
		}
	}
}

func TestReleasePagesEndsWithAnErrorAtItsBound(t *testing.T) {
	var requests int

	for name, client := range releaseClients(t, endlessReleases(&requests)) {
		requests = 0

		var (
			pages int
			errs  []error
			limit *github.PageLimitError
		)

		for page, err := range client.ReleasePages(t.Context(), "o", "r", github.ListOptions{MaxPages: 2}) {
			if err != nil {
				errs = append(errs, err)

				if page != nil {
					t.Errorf("%s: an error came with the page %+v", name, page)
				}

				continue
			}

			pages++
		}

		if pages != 2 || requests != 2 || len(errs) != 1 || !errors.As(errs[0], &limit) {
			t.Errorf("%s: %d pages, %d requests, errors %v, want 2, 2 and one *PageLimitError", name, pages, requests, errs)
		}
	}
}
