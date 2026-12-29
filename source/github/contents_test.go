package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/httpclient"
)

// serving returns a client of a server that answers every request with body as contentType, and a
// function that returns the requests the server got.
func serving(t *testing.T, contentType, body string, opts ...Option) (*ReadClient, func() []*http.Request) {
	t.Helper()

	var (
		mu       sync.Mutex
		requests []*http.Request
	)

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		requests = append(requests, r.Clone(context.WithoutCancel(r.Context())))
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("ETag", `"raw"`)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)

	c, err := NewReadClient("tool", "", append(opts, WithAPIURL(s.URL), WithLogger(logging.Discard()))...)
	if err != nil {
		t.Fatal(err)
	}

	return c, func() []*http.Request {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(requests)
	}
}

const rawContentType = rawAccept + "; charset=utf-8"

func TestFileContent(t *testing.T) {
	for _, tc := range []struct{ path, ref, want string }{
		{"README.md", "", "/repos/o/r/contents/README.md"},
		{"a dir/b?#%.json", "feature/x&y", "/repos/o/r/contents/a%20dir/b%3F%23%25.json?ref=feature%2Fx%26y"},
	} {
		c, requests := serving(t, rawContentType, `{"type": "file"}`)

		got, err := c.FileContent(t.Context(), "o", "r", tc.path, tc.ref, 16)
		if err != nil || string(got) != `{"type": "file"}` {
			t.Fatalf("FileContent() = %q, %v", got, err)
		}

		sent := requests()
		if len(sent) != 1 {
			t.Fatalf("%d requests, want 1", len(sent))
		}

		if r := sent[0]; r.Method != http.MethodGet || r.URL.RequestURI() != tc.want || r.Header.Get("Accept") != rawAccept {
			t.Errorf("request = %s %s, Accept %q, want GET %s, Accept %q",
				r.Method, r.URL.RequestURI(), r.Header.Get("Accept"), tc.want, rawAccept)
		}
	}
}

func TestAFileAboveItsCapIsAnErrorAndNotACutFile(t *testing.T) {
	c, _ := serving(t, rawContentType, "12345")

	got, err := c.FileContent(t.Context(), "o", "r", "f", "", 4)

	var tooLarge *httpclient.ResponseTooLargeError
	if got != nil || !errors.As(err, &tooLarge) || tooLarge.Limit != 4 {
		t.Errorf("FileContent() = %q, %v, want a *ResponseTooLargeError of 4 bytes", got, err)
	}

	if got, err = c.FileContent(t.Context(), "o", "r", "f", "", 5); err != nil || string(got) != "12345" {
		t.Errorf("at the cap: FileContent() = %q, %v", got, err)
	}
}

func TestAnAnswerThatIsNotAFileIsAnError(t *testing.T) {
	for _, contentType := range []string{"application/json; charset=utf-8", "text/html", ""} {
		c, _ := serving(t, contentType, `[{"type": "file", "name": "a"}]`)

		if got, err := c.FileContent(t.Context(), "o", "r", "dir", "", 1<<10); got != nil || err == nil {
			t.Errorf("%q: FileContent() = %q, %v, want an error", contentType, got, err)
		}
	}
}

func TestFileContentSendsNothingItRefuses(t *testing.T) {
	c, requests := serving(t, rawContentType, "x")

	for _, call := range []struct {
		path     string
		maxBytes int64
	}{{"f", 0}, {"f", -1}, {"../../../x", 1}, {"a/./b", 1}} {
		if _, err := c.FileContent(t.Context(), "o", "r", call.path, "", call.maxBytes); err == nil {
			t.Errorf("FileContent(%q, %d) succeeded", call.path, call.maxBytes)
		}
	}

	if got := len(requests()); got != 0 {
		t.Errorf("%d requests were sent", got)
	}
}

// countingCache holds a JSON answer for every URL.
type countingCache struct {
	gets, puts int
}

func (c *countingCache) Get(context.Context, string) (CachedResponse, bool) {
	c.gets++

	return CachedResponse{ETag: `"json"`, Body: []byte(`{}`)}, true
}

func (c *countingCache) Put(context.Context, string, CachedResponse) error {
	c.puts++

	return nil
}

func TestFileContentStaysOutOfTheCache(t *testing.T) {
	cache := &countingCache{}
	c, requests := serving(t, rawContentType, "bytes", WithCache(cache))

	if _, err := c.FileContent(t.Context(), "o", "r", "f", "", 16); err != nil {
		t.Fatal(err)
	}

	if cache.gets != 0 || cache.puts != 0 || requests()[0].Header.Get("If-None-Match") != "" {
		t.Errorf("%d gets, %d puts, If-None-Match %q", cache.gets, cache.puts, requests()[0].Header.Get("If-None-Match"))
	}
}
