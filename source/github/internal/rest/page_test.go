package rest

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
)

func TestList(t *testing.T) {
	const next = `<https://elsewhere.example/x?page=9>; rel="next", <https://elsewhere.example/x?page=9>; rel="last"`

	full := answer(200, `[1,2]`)
	more := answer(200, `[1,2]`, "Link", next)

	tests := map[string]struct {
		opts    ListOptions
		answers []http.HandlerFunc
		// items is nil when the call fails.
		items    []int
		requests int
		err      error
	}{
		"an empty first page":           {ListOptions{2, 0}, []http.HandlerFunc{answer(200, `[]`)}, []int{}, 1, nil},
		"a short page":                  {ListOptions{2, 0}, []http.HandlerFunc{answer(200, `[1]`)}, []int{1}, 1, nil},
		"a full page without a Link":    {ListOptions{2, 0}, []http.HandlerFunc{full}, []int{1, 2}, 1, nil},
		"a full page with a next link":  {ListOptions{2, 0}, []http.HandlerFunc{more, answer(200, `[3]`)}, []int{1, 2, 3}, 2, nil},
		"a short page with a next link": {ListOptions{3, 0}, []http.HandlerFunc{more, answer(200, `[3]`)}, []int{1, 2, 3}, 2, nil},
		"a full page with a Link and no next": {
			ListOptions{2, 0},
			[]http.HandlerFunc{answer(200, `[1,2]`, "Link", `<https://x.example/?page=1>; rel="prev"`)},
			[]int{1, 2},
			1,
			nil,
		},
		"exactly the page limit": {
			ListOptions{2, 2},
			[]http.HandlerFunc{more, answer(200, `[3,4]`, "Link", `<u>; rel="prev"`)},
			[]int{1, 2, 3, 4},
			2,
			nil,
		},
		"a next link at the page limit": {
			ListOptions{2, 2},
			[]http.HandlerFunc{more},
			nil,
			2,
			&PageLimitError{Path: "/x", PageSize: 2, MaxPages: 2},
		},
		"exactly the page limit without a Link": {
			ListOptions{2, 2},
			[]http.HandlerFunc{more, answer(200, `[3,4]`)},
			[]int{1, 2, 3, 4},
			2,
			nil,
		},
		"an empty page with a next link": {
			ListOptions{2, 0},
			[]http.HandlerFunc{more, answer(200, `[]`, "Link", next), answer(200, `[3]`)},
			[]int{1, 2, 3},
			3,
			nil,
		},
		"the default page limit": {
			ListOptions{},
			[]http.HandlerFunc{more},
			nil,
			40,
			&PageLimitError{Path: "/x", PageSize: 100, MaxPages: 40},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.answers...)

			items, err := List[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, tt.opts)
			if !reflect.DeepEqual(err, tt.err) || !reflect.DeepEqual(items, tt.items) {
				t.Errorf("items = %#v, err = %v, want %#v, %v", items, err, tt.items, tt.err)
			}

			if got := len(s.received()); got != tt.requests {
				t.Errorf("server got %d requests, want %d", got, tt.requests)
			}
		})
	}
}

func TestPages(t *testing.T) {
	more := answer(200, `[1,2]`, "Link", `<u>; rel="next"`)

	tests := map[string]struct {
		// stop is how many yields the caller takes before it breaks, and 0 for all.
		stop     int
		yields   int
		requests int
		err      error
	}{
		"the caller stops":      {1, 1, 1, nil},
		"the page limit is met": {0, 3, 2, &PageLimitError{Path: "/x", PageSize: 2, MaxPages: 2}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, more)

			var (
				yields int
				last   error
			)

			opts := ListOptions{PageSize: 2, MaxPages: 2}
			for items, err := range Pages[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, opts) {
				yields++
				last = err

				if (err == nil) != (len(items) == 2) {
					t.Errorf("items = %v, err = %v", items, err)
				}

				if yields == tt.stop {
					break
				}
			}

			if got := len(s.received()); yields != tt.yields || got != tt.requests || !reflect.DeepEqual(last, tt.err) {
				t.Errorf("%d yields, %d requests, last error %v, want %d, %d, %v", yields, got, last, tt.yields, tt.requests, tt.err)
			}
		})
	}
}

func TestListQuery(t *testing.T) {
	s := newServer(t, answer(200, `[1]`, "Link", `<https://elsewhere.example/y?cursor=z>; rel="next"`), answer(200, `[]`))
	query := url.Values{"state": {"all"}}

	_, err := List[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x?a=1", Query: query}, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	var uris []string
	for _, r := range s.received() {
		uris = append(uris, r.uri)
	}

	want := []string{"/x?a=1&page=1&per_page=100&state=all", "/x?a=1&page=2&per_page=100&state=all"}
	if !slices.Equal(uris, want) {
		t.Errorf("requests = %q, want %q", uris, want)
	}

	if !reflect.DeepEqual(query, url.Values{"state": {"all"}}) {
		t.Errorf("the query of the caller is %v", query)
	}
}

func TestListCursor(t *testing.T) {
	s := newServer(t,
		answer(200, `[1]`, "Link", `<https://elsewhere.example/y?page=2&after=abc>; rel="next"`),
		answer(200, `[2]`))

	items, err := List[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, ListOptions{})
	if err != nil || !slices.Equal(items, []int{1, 2}) {
		t.Fatalf("items = %v, err = %v", items, err)
	}

	var uris []string
	for _, r := range s.received() {
		uris = append(uris, r.uri)
	}

	want := []string{"/x?page=1&per_page=100", "/x?after=abc&per_page=100"}
	if !slices.Equal(uris, want) {
		t.Errorf("requests = %q, want %q", uris, want)
	}
}

func TestListFollowsANextLinkThatDoesNotParseByPage(t *testing.T) {
	s := newServer(t, answer(200, `[1]`, "Link", `<:?after=abc>; rel="next"`), answer(200, `[2]`))

	items, err := List[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, ListOptions{})
	if err != nil || !slices.Equal(items, []int{1, 2}) {
		t.Fatalf("items = %v, err = %v", items, err)
	}

	var uris []string
	for _, r := range s.received() {
		uris = append(uris, r.uri)
	}

	want := []string{"/x?page=1&per_page=100", "/x?page=2&per_page=100"}
	if !slices.Equal(uris, want) {
		t.Errorf("requests = %q, want %q", uris, want)
	}
}

func TestListDropsACursorTheNextLinkDoesNotName(t *testing.T) {
	s := newServer(t,
		answer(200, `[1]`, "Link", `<u?after=abc>; rel="next"`),
		answer(200, `[2]`, "Link", `<u>; rel="next"`),
		answer(200, `[3]`))

	items, err := List[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, ListOptions{})
	if err != nil || !slices.Equal(items, []int{1, 2, 3}) {
		t.Fatalf("items = %v, err = %v", items, err)
	}

	var uris []string
	for _, r := range s.received() {
		uris = append(uris, r.uri)
	}

	want := []string{"/x?page=1&per_page=100", "/x?after=abc&per_page=100", "/x?page=3&per_page=100"}
	if !slices.Equal(uris, want) {
		t.Errorf("requests = %q, want %q", uris, want)
	}
}

func TestListRefusesOptions(t *testing.T) {
	for name, opts := range map[string]ListOptions{
		"a negative page size":  {PageSize: -1},
		"a page size past 100":  {PageSize: 101},
		"a negative page limit": {MaxPages: -1},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, answer(200, `[]`))

			items, err := List[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, opts)
			if err == nil || items != nil || len(s.received()) != 0 {
				t.Errorf("items = %v, err = %v after %d requests", items, err, len(s.received()))
			}

			wrapped, err := ListWrapped[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, "runs", opts)
			if err == nil || wrapped != nil || len(s.received()) != 0 {
				t.Errorf("wrapped items = %v, err = %v after %d requests", wrapped, err, len(s.received()))
			}

			with, value, err := ListWrappedWith[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"},
				"runs", "state", opts)
			if err == nil || with != nil || value != "" || len(s.received()) != 0 {
				t.Errorf("items = %v, value = %q, err = %v after %d requests", with, value, err, len(s.received()))
			}
		})
	}
}

func TestListFailsWhole(t *testing.T) {
	first := answer(200, `[1,2]`, "Link", `<u>; rel="next"`)

	for name, second := range map[string]http.HandlerFunc{
		"a refused page": answer(404, ""),
		"a null page":    answer(200, `null`),
		"an object page": answer(200, `{}`),
		"an empty body":  answer(200, ""),
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, first, second)

			items, err := List[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, ListOptions{PageSize: 2})
			if err == nil || items != nil {
				t.Errorf("items = %v, err = %v", items, err)
			}
		})
	}
}

func TestListWrapped(t *testing.T) {
	page := func(body string) http.HandlerFunc { return answer(200, body) }
	first := answer(200, `{"total_count":3,"runs":[1,2]}`, "Link", `<u>; rel="next"`)

	tests := map[string]struct {
		answers []http.HandlerFunc
		// items is nil when the call fails, with incomplete or with another error.
		items      []int
		incomplete *IncompleteListError
	}{
		"a whole list":  {[]http.HandlerFunc{first, page(`{"total_count":3,"runs":[3]}`)}, []int{1, 2, 3}, nil},
		"an empty list": {[]http.HandlerFunc{page(`{"total_count":0,"runs":[]}`)}, []int{}, nil},
		"a changed total": {
			[]http.HandlerFunc{first, page(`{"total_count":4,"runs":[3]}`)},
			nil,
			&IncompleteListError{Path: "/x", Want: 3, Got: 4},
		},
		"more items than the total": {
			[]http.HandlerFunc{first, page(`{"total_count":3,"runs":[3,4]}`)},
			nil,
			&IncompleteListError{Path: "/x", Want: 3, Got: 4},
		},
		"fewer items than the total": {
			[]http.HandlerFunc{first, page(`{"total_count":3,"runs":[]}`)},
			nil,
			&IncompleteListError{Path: "/x", Want: 3, Got: 2},
		},
		"a refused page":   {[]http.HandlerFunc{first, answer(404, "")}, nil, nil},
		"no list":          {[]http.HandlerFunc{page(`{"total_count":0}`)}, nil, nil},
		"a null list":      {[]http.HandlerFunc{page(`{"total_count":0,"runs":null}`)}, nil, nil},
		"a list of a kind": {[]http.HandlerFunc{page(`{"total_count":0,"runs":{}}`)}, nil, nil},
		"no total":         {[]http.HandlerFunc{page(`{"runs":[]}`)}, nil, nil},
		"a null total":     {[]http.HandlerFunc{page(`{"total_count":null,"runs":[]}`)}, nil, nil},
		"a null answer":    {[]http.HandlerFunc{page(`null`)}, nil, nil},
		"a bare array":     {[]http.HandlerFunc{page(`[]`)}, nil, nil},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.answers...)

			items, err := ListWrapped[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x?a=1"}, "runs",
				ListOptions{PageSize: 2})
			if !reflect.DeepEqual(items, tt.items) || (err == nil) != (tt.items != nil) {
				t.Errorf("items = %#v, err = %v", items, err)
			}

			var incomplete *IncompleteListError
			if errors.As(err, &incomplete) != (tt.incomplete != nil) || !reflect.DeepEqual(incomplete, tt.incomplete) {
				t.Errorf("err = %v, want %v", err, tt.incomplete)
			}
		})
	}
}

func TestListWrappedWith(t *testing.T) {
	first := answer(200, `{"state":"a","total_count":2,"runs":[1]}`, "Link", `<u>; rel="next"`)

	for name, tt := range map[string]struct {
		second string
		items  []int
		state  string
		err    string
	}{
		"the same field": {`{"state":"a","total_count":2,"runs":[2]}`, []int{1, 2}, "a", ""},
		"a changed field": {
			`{"state":"b","total_count":2,"runs":[2]}`, nil, "",
			"github: list /x: incomplete: state changed between pages",
		},
		"a short list": {
			`{"state":"a","total_count":2,"runs":[]}`, nil, "",
			"github: list /x: incomplete: want 2 items, got 1",
		},
		"no field":     {`{"total_count":2,"runs":[2]}`, nil, "", "github: list /x: the answer holds no state"},
		"a null field": {`{"state":null,"total_count":2,"runs":[2]}`, nil, "", "github: list /x: the answer holds no state"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, first, answer(200, tt.second))

			items, state, err := ListWrappedWith[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"},
				"runs", "state", ListOptions{})

			message := ""
			if err != nil {
				message = err.Error()
			}

			if !reflect.DeepEqual(items, tt.items) || state != tt.state || message != tt.err {
				t.Errorf("items = %#v, state = %q, err = %v", items, state, err)
			}
		})
	}
}

func TestListWrappedWithNoFieldReturnsNoString(t *testing.T) {
	s := newServer(t, answer(200, `{"state":"a","total_count":1,"runs":[1]}`))

	items, value, err := ListWrappedWith[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"},
		"runs", "", ListOptions{})
	if err != nil || value != "" || !slices.Equal(items, []int{1}) {
		t.Errorf("items = %v, value = %q, err = %v", items, value, err)
	}
}

func TestListWrappedTotalPastPageLimit(t *testing.T) {
	const next = `<u>; rel="next"`

	for name, tt := range map[string]struct {
		opts     ListOptions
		total    int
		requests int
	}{
		"one item past the limit":       {ListOptions{PageSize: 2, MaxPages: 2}, 5, 1},
		"one item past the default":     {ListOptions{}, 4001, 1},
		"the largest total":             {ListOptions{PageSize: 2, MaxPages: 2}, math.MaxInt, 1},
		"a total that fills the limit":  {ListOptions{PageSize: 1, MaxPages: 2}, 2, 2},
		"a limit whose product is huge": {ListOptions{PageSize: 2, MaxPages: math.MaxInt}, 2, 2},
	} {
		t.Run(name, func(t *testing.T) {
			body := fmt.Sprintf(`{"total_count":%d,"runs":[1]}`, tt.total)
			s := newServer(t, answer(200, body, "Link", next), answer(200, body, "Link", `<u>; rel="prev"`))

			_, err := ListWrapped[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, "runs", tt.opts)

			var limit *PageLimitError
			if errors.As(err, &limit) != (tt.requests == 1) {
				t.Errorf("err = %v", err)
			}

			if got := len(s.received()); got != tt.requests {
				t.Errorf("server got %d requests, want %d", got, tt.requests)
			}
		})
	}
}

func TestListCappedStopsAtItsLimit(t *testing.T) {
	s := newServer(t, answer(200, `[1,2]`, "Link", `<u>; rel="next"`))

	// The limit of the Cap is reached on the page that is also the last one MaxPages allows.
	items, err := ListCapped[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x?a=1"}, 4,
		ListOptions{PageSize: 2, MaxPages: 2})

	want := &IncompleteListError{Path: "/x", Limit: 4}
	if items != nil || !reflect.DeepEqual(err, error(want)) {
		t.Errorf("items = %v, err = %v, want %v", items, err, want)
	}

	if got := len(s.received()); got != 2 {
		t.Errorf("server got %d requests, want 2", got)
	}
}

func TestListWrappedCappedByItsItems(t *testing.T) {
	for name, tt := range map[string]struct {
		total int
		items []int
		err   error
	}{
		"a total below the limit": {2, []int{1, 2}, nil},
		"a total at the limit":    {3, nil, &IncompleteListError{Path: "/x", Limit: 3}},
		// The total also needs more pages than MaxPages allows.
		"a total past the page limit": {5000, nil, &IncompleteListError{Path: "/x", Limit: 3}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, answer(200, fmt.Sprintf(`{"total_count":%d,"runs":[1,2]}`, tt.total)))

			items, err := ListWrappedCapped[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, "runs",
				Cap{Limit: 3}, ListOptions{})
			if !reflect.DeepEqual(items, tt.items) || !reflect.DeepEqual(err, tt.err) {
				t.Errorf("items = %#v, err = %v, want %#v, %v", items, err, tt.items, tt.err)
			}
		})
	}
}

func TestListWrappedCappedByAnotherList(t *testing.T) {
	whole := answer(200, `{"total_count":1,"runs":[1]}`)
	short := answer(200, `{"total_count":2,"runs":[1]}`)
	below := answer(200, `{"total_count":2}`)
	reached := answer(200, `{"total_count":3}`)

	for name, tt := range map[string]struct {
		list, count http.HandlerFunc
		items       []int
		requests    int
		err         string
	}{
		"a whole list below the limit": {whole, below, []int{1}, 2, ""},
		"a whole list at the limit":    {whole, reached, nil, 2, "github: list /x: incomplete: may be cut, GitHub covers at most 3"},
		"a short list below the limit": {short, below, nil, 2, "github: list /x: incomplete: want 2 items, got 1"},
		"a short list at the limit":    {short, reached, nil, 2, "github: list /x: incomplete: may be cut, GitHub covers at most 3"},
		"no count":                     {whole, answer(200, `{}`), nil, 2, "github: count /y: the answer holds no total_count"},
		"a refused count":              {whole, answer(404, ""), nil, 2, "github: GET /y: status 404: Not Found"},
		"a refused list":               {answer(404, ""), reached, nil, 1, "github: GET /x: status 404: Not Found"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.list, tt.count)

			items, err := ListWrappedCapped[int](t.Context(), newClient(t, s.URL), Request{Method: "GET", Path: "/x"}, "runs",
				Cap{Limit: 3, Of: "/y"}, ListOptions{})

			message := ""
			if err != nil {
				message = err.Error()
			}

			if !reflect.DeepEqual(items, tt.items) || message != tt.err {
				t.Errorf("items = %#v, err = %q, want %#v, %q", items, message, tt.items, tt.err)
			}

			if got := len(s.received()); got != tt.requests {
				t.Errorf("server got %d requests, want %d", got, tt.requests)
			}
		})
	}
}

func TestDecodeWrappedFailsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"a body that is no object": `[]`,
		"no total":                 `{"runs":[]}`,
		"no list":                  `{"total_count":1}`,
		"items of another type":    `{"total_count":1,"runs":["a"]}`,
		"a null list":              `{"total_count":1,"runs":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			items, count, err := decodeWrapped[int]([]byte(body), "runs")
			if items != nil || count != 0 || err == nil {
				t.Errorf("items = %#v, count = %d, err = %v, want nil, 0 and an error", items, count, err)
			}
		})
	}
}

func TestReadTotalFailsWithZero(t *testing.T) {
	for name, count := range map[string]http.HandlerFunc{
		"a refused page":           answer(404, ""),
		"a body that is no object": answer(200, `[]`),
		"no total":                 answer(200, `{}`),
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, count)

			total, err := readTotal(t.Context(), newClient(t, s.URL), "/y")
			if total != 0 || err == nil {
				t.Errorf("total = %d, err = %v, want 0 and an error", total, err)
			}
		})
	}
}

func TestDecodeTotalFailsWithZero(t *testing.T) {
	total, err := decodeTotal(nil)
	if total != 0 || err == nil {
		t.Errorf("total = %d, err = %v, want 0 and an error", total, err)
	}
}

func TestDecodeStringFailsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"a body that is no object": `[]`,
		"no field":                 `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			value, err := decodeString([]byte(body), "state")
			if value != "" || err == nil {
				t.Errorf("value = %q, err = %v, want an empty string and an error", value, err)
			}
		})
	}
}

func TestNextLinkFailsEmpty(t *testing.T) {
	target, ok := nextLink([]string{`<u>; rel="prev"`})
	if target != "" || ok {
		t.Errorf("target = %q, ok = %t, want an empty string and false", target, ok)
	}
}

func TestHasNext(t *testing.T) {
	for value, want := range map[string]bool{
		`<u>; rel="next"`:                        true,
		`<u>; rel=next`:                          true,
		`<u>; rel=next, <v>; rel=last`:           true,
		`<u>; rel="prev", <v>; rel="next"`:       true,
		`<u>; rel="last next"`:                   true,
		`<u>; title="t"; REL = "Next"`:           true,
		`<u>; rel="prev", <v>; rel="first"`:      false,
		`<https://x/?q=next&rel=next>; rel=prev`: false,
		`<https://x/?q=;rel="next">; rel=last`:   false,
		`<u>; rel="nextpage"`:                    false,
		`<u>; title="next"`:                      false,
		`next`:                                   false,
		``:                                       false,
	} {
		if got := hasNext([]string{value}); got != want {
			t.Errorf("hasNext(%q) = %t", value, got)
		}
	}
}
