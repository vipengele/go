package github

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.vipengele.org/commons/logging"
)

// linkToNext is a Link header that announces a further page.
const linkToNext = `<u>; rel="next"`

// answering returns a client of a server that gives every request body, with links as its Link
// header, and a function that returns the requests the server got, each as its method and its escaped
// path with the query.
func answering(t *testing.T, body string, links ...string) (*ReadClient, func() []string) {
	t.Helper()

	var (
		mu       sync.Mutex
		requests []string
	)

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		for _, link := range links {
			w.Header().Add("Link", link)
		}

		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)

	c, err := NewReadClient("tool", "", WithAPIURL(s.URL), WithLogger(logging.Discard()))
	if err != nil {
		t.Fatal(err)
	}

	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(requests)
	}
}

func wantRequest(t *testing.T, requests func() []string, want string) {
	t.Helper()

	if got := requests(); !slices.Equal(got, []string{want}) {
		t.Errorf("requests = %q, want %q", got, want)
	}
}

// wantPageLimit checks the error of a list of one item a page that was read for one page.
func wantPageLimit(t *testing.T, items int, err error) {
	t.Helper()

	var limit *PageLimitError
	if !errors.As(err, &limit) || items != 0 {
		t.Errorf("%d items, err = %v, want a *PageLimitError and no items", items, err)
	}
}

func TestAnOwnerAndARepositoryStayInTheirSegments(t *testing.T) {
	c, requests := answering(t, `{}`)

	if _, err := c.PullRequest(t.Context(), "a/b", "c?d#e", 1); err != nil {
		t.Fatal(err)
	}

	wantRequest(t, requests, "GET /repos/a%2Fb/c%3Fd%23e/pulls/1")
}

func TestAnObjectThatIsNullOrNotJSONIsAnError(t *testing.T) {
	for _, body := range []string{`null`, `[`} {
		c, _ := answering(t, body)

		pull, err := c.PullRequest(t.Context(), "o", "r", 1)
		if pull != nil || err == nil || !strings.Contains(err.Error(), "/repos/o/r/pulls/1") {
			t.Errorf("%s: PullRequest() = %v, %v", body, pull, err)
		}
	}
}
