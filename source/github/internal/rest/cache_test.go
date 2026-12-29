package rest

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
)

type mapCache struct {
	mu      sync.Mutex
	entries map[string]CachedResponse
	gets    int
	puts    int
	fail    error
}

func newMapCache() *mapCache { return &mapCache{entries: map[string]CachedResponse{}} }

func (c *mapCache) Get(_ context.Context, url string) (CachedResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.gets++
	entry, ok := c.entries[url]

	return entry, ok && c.fail == nil
}

func (c *mapCache) Put(_ context.Context, url string, r CachedResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.puts++
	if c.fail == nil {
		c.entries[url] = r
	}

	return c.fail
}

func get(t *testing.T, c *Client, r Request) *Response {
	t.Helper()

	r.Method = http.MethodGet

	resp, err := c.Read(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}

	return resp
}

func conditions(s *server) []string {
	var sent []string
	for _, r := range s.received() {
		sent = append(sent, r.header.Get("If-None-Match"))
	}

	return sent
}

func TestCacheHoldsOnlyGetsThatRead(t *testing.T) {
	s := newServer(t, answer(200, `{"data":{}}`, "ETag", `"a"`))
	cache := newMapCache()
	c := newClient(t, s.URL, WithCache(cache))

	for _, send := range []func() error{
		func() error {
			_, err := c.Write(t.Context(), Request{Method: http.MethodGet, Path: "/x"})

			return err
		},
		func() error {
			return c.Query(t.Context(), GraphQLQuery{Name: "Q", Text: "{ a }"}, &struct{}{})
		},
		func() error {
			_, err := c.Read(t.Context(), Request{Method: http.MethodGet, Path: "/x", HandlesNotModified: true})

			return err
		},
		func() error {
			_, err := c.Read(t.Context(), Request{Method: http.MethodGet, Path: "/x",
				Header: http.Header{"if-none-match": {`"own"`}}})

			return err
		},
	} {
		if err := send(); err != nil {
			t.Fatal(err)
		}
	}

	if cache.gets != 0 || cache.puts != 0 {
		t.Errorf("the cache was asked %d times and written %d times", cache.gets, cache.puts)
	}
}

func TestCacheKeyIsTheURLSent(t *testing.T) {
	s := newServer(t, answer(200, `[]`, "ETag", `"a"`))
	cache := newMapCache()
	c := newClient(t, s.URL+"/api/v3", WithCache(cache))

	get(t, c, Request{Path: "/x?a=1", Query: map[string][]string{"page": {"2"}}})

	if _, ok := cache.entries[s.URL+"/api/v3/x?a=1&page=2"]; !ok {
		t.Errorf("entries = %v", cache.entries)
	}
}

func TestCacheSendsAConditionOnlyForAnETag(t *testing.T) {
	s := newServer(t, answer(200, `1`))
	cache := newMapCache()
	cache.entries[s.URL+"/empty"] = CachedResponse{Body: []byte(`0`)}
	cache.entries[s.URL+"/held"] = CachedResponse{ETag: `"a"`}
	c := newClient(t, s.URL, WithCache(cache))

	for _, path := range []string{"/none", "/empty", "/held"} {
		get(t, c, Request{Path: path})
	}

	if got := conditions(s); !slices.Equal(got, []string{"", "", `"a"`}) {
		t.Errorf("If-None-Match = %q", got)
	}
}

func TestCacheAnswersNotModified(t *testing.T) {
	s := newServer(t,
		answer(200, `[1]`, "ETag", `"a"`, "Link", `<u>; rel="next"`),
		answer(304, ""),
		answer(304, "", "Link", `<u>; rel="prev"`))
	c := newClient(t, s.URL, WithCache(newMapCache()))

	get(t, c, Request{Path: "/x"})

	for _, link := range []string{`<u>; rel="next"`, `<u>; rel="prev"`} {
		resp := get(t, c, Request{Path: "/x"})
		if resp.StatusCode != 200 || string(resp.Body) != `[1]` || resp.Header.Get("Link") != link {
			t.Errorf("response = %d %s %q, want the Link %q", resp.StatusCode, resp.Body, resp.Header.Get("Link"), link)
		}
	}
}

func TestCacheStoresOnlyA200WithAnETag(t *testing.T) {
	s := newServer(t,
		answer(200, `1`, "ETag", `"a"`),
		answer(200, `2`, "ETag", `"b"`),
		answer(200, `3`),
		answer(202, `4`, "ETag", `"c"`),
		answer(200, `too long`, "ETag", `"d"`),
		loseBody)
	cache := newMapCache()
	c := newClient(t, s.URL, WithCache(cache), WithMaxResponseBytes(4), WithClock(newSleepClock()))

	for range 4 {
		get(t, c, Request{Path: "/x"})
	}

	for range 2 {
		if _, err := c.Read(t.Context(), Request{Method: http.MethodGet, Path: "/x"}); err == nil {
			t.Fatal("no error")
		}
	}

	if got := cache.entries[s.URL+"/x"]; got.ETag != `"b"` || string(got.Body) != `2` || cache.puts != 2 {
		t.Errorf("entry = %s %s after %d puts", got.ETag, got.Body, cache.puts)
	}
}

func TestCacheThatFailsDoesNotFailTheCall(t *testing.T) {
	s := newServer(t, answer(200, `1`, "ETag", `"a"`))
	cache := newMapCache()
	cache.fail = errors.New("disk")
	c := newClient(t, s.URL, WithCache(cache))

	if resp := get(t, c, Request{Path: "/x"}); string(resp.Body) != `1` {
		t.Errorf("body = %s", resp.Body)
	}

	if cache.gets != 1 || cache.puts != 1 {
		t.Errorf("gets = %d, puts = %d", cache.gets, cache.puts)
	}
}

func TestCacheIsNotWrittenOnceTheContextHasEnded(t *testing.T) {
	cache := newMapCache()
	c := newClient(t, "https://api.invalid", WithCache(cache))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	c.cachedAnswer(ctx, &call{url: "u"}, &Response{StatusCode: 200, Header: http.Header{"Etag": {`"a"`}}})

	if cache.puts != 0 {
		t.Errorf("puts = %d", cache.puts)
	}
}

func TestCacheDoesNotAnswerAnError(t *testing.T) {
	for _, status := range []int{404, 500} {
		s := newServer(t, answer(status, `{}`))
		cache := newMapCache()
		cache.entries[s.URL+"/x"] = CachedResponse{ETag: `"a"`, Body: []byte(`1`)}
		c := newClient(t, s.URL, WithCache(cache), WithClock(newSleepClock()))

		resp, err := c.Read(t.Context(), Request{Method: http.MethodGet, Path: "/x"})

		var refused *StatusError
		if resp != nil || !errors.As(err, &refused) || refused.StatusCode != status {
			t.Errorf("%d: response = %v, error = %v", status, resp, err)
		}
	}
}

func TestNotModifiedWithoutAnEntryIsAnError(t *testing.T) {
	s := newServer(t, answer(304, ""))
	c := newClient(t, s.URL, WithCache(newMapCache()))

	_, err := c.Read(t.Context(), Request{Method: http.MethodGet, Path: "/x"})

	var refused *StatusError
	if !errors.As(err, &refused) || refused.StatusCode != 304 {
		t.Errorf("error = %v", err)
	}
}

func TestCacheSharesNoBody(t *testing.T) {
	s := newServer(t, answer(200, `1`, "ETag", `"a"`), answer(304, ""))
	c := newClient(t, s.URL, WithCache(newMapCache()))

	for range 3 {
		resp := get(t, c, Request{Path: "/x"})
		if string(resp.Body) != `1` {
			t.Fatalf("body = %s", resp.Body)
		}

		resp.Body[0] = '9'
	}
}

func TestCachedListReturnsWhatWasAddedAfterItsLastPage(t *testing.T) {
	const next = `<u>; rel="next"`

	for name, test := range map[string]struct {
		last   string
		second []http.HandlerFunc
		want   []int
	}{
		"a short last page that grew": {
			`[3]`,
			[]http.HandlerFunc{answer(200, `[3,4]`, "ETag", `"c"`)},
			[]int{1, 2, 3, 4},
		},
		"a full last page followed by another": {
			`[3,4]`,
			[]http.HandlerFunc{answer(200, `[3,4]`, "ETag", `"b"`, "Link", next), answer(200, `[5]`, "ETag", `"c"`)},
			[]int{1, 2, 3, 4, 5},
		},
	} {
		t.Run(name, func(t *testing.T) {
			answers := []http.HandlerFunc{
				answer(200, `[1,2]`, "ETag", `"a"`, "Link", next),
				answer(200, test.last, "ETag", `"b"`),
				answer(304, ""),
			}
			s := newServer(t, append(answers, test.second...)...)
			c := newClient(t, s.URL, WithCache(newMapCache()))

			var got []int
			for range 2 {
				var err error

				got, err = List[int](t.Context(), c, Request{Method: http.MethodGet, Path: "/x"}, ListOptions{PageSize: 2})
				if err != nil {
					t.Fatal(err)
				}
			}

			if !slices.Equal(got, test.want) {
				t.Errorf("list = %v, want %v", got, test.want)
			}

			// The second read is conditional on the first page only.
			if got := conditions(s)[:4]; !slices.Equal(got, []string{"", "", `"a"`, ""}) {
				t.Errorf("If-None-Match = %q", got)
			}
		})
	}
}

func TestCachedListThatFillsThePageLimitIsReadAgain(t *testing.T) {
	last := answer(200, `[3,4]`, "ETag", `"b"`, "Link", `<u>; rel="prev"`)
	s := newServer(t,
		answer(200, `[1,2]`, "ETag", `"a"`, "Link", `<u>; rel="next"`),
		last,
		answer(304, ""),
		last)
	cache := newMapCache()
	c := newClient(t, s.URL, WithCache(cache))

	for range 2 {
		got, err := List[int](t.Context(), c, Request{Method: http.MethodGet, Path: "/x"},
			ListOptions{PageSize: 2, MaxPages: 2})
		if err != nil || !slices.Equal(got, []int{1, 2, 3, 4}) {
			t.Fatalf("list = %v, %v", got, err)
		}
	}

	if got := conditions(s); !slices.Equal(got, []string{"", "", `"a"`, ""}) {
		t.Errorf("If-None-Match = %q", got)
	}

	if cache.puts != 1 {
		t.Errorf("puts = %d, want the first page alone", cache.puts)
	}
}

func TestCachedListThatShrankToThePageLimitFits(t *testing.T) {
	answers := []http.HandlerFunc{
		answer(200, `[1,2]`, "ETag", `"a"`, "Link", `<u>; rel="next"`),
		answer(200, `[1,2]`, "ETag", `"a"`),
	}
	served := 0
	s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		// The ETag covers the body alone, so a 304 says nothing of the next page and holds no Link.
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)

			return
		}

		answers[served](w, r)
		served++
	})
	c := newClient(t, s.URL, WithCache(newMapCache()))
	read := func() ([]int, error) {
		return List[int](t.Context(), c, Request{Method: http.MethodGet, Path: "/x"},
			ListOptions{PageSize: 2, MaxPages: 1})
	}

	var limited *PageLimitError
	if got, err := read(); !errors.As(err, &limited) {
		t.Fatalf("list = %v, %v, want a *PageLimitError", got, err)
	}

	if got, err := read(); err != nil || !slices.Equal(got, []int{1, 2}) {
		t.Errorf("list = %v, %v", got, err)
	}

	if got := conditions(s); !slices.Equal(got, []string{"", ""}) {
		t.Errorf("If-None-Match = %q", got)
	}
}
