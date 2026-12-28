package rest

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/httpclient"
)

// A sentQuery is the body of a GraphQL request as the server got it.
type sentQuery struct {
	Query         string
	OperationName string
	Variables     map[string]any
}

func (s *server) queries(t *testing.T) []sentQuery {
	t.Helper()

	var queries []sentQuery

	for _, r := range s.received() {
		var q sentQuery
		if err := json.Unmarshal([]byte(r.body), &q); err != nil {
			t.Fatal(err)
		}

		queries = append(queries, q)
	}

	return queries
}

func TestQueryNamesTheOperationThatRuns(t *testing.T) {
	s := newServer(t, answer(200, `{"data":{"viewer":{"login":"o"}}}`))

	var out struct{ Viewer struct{ Login string } }

	err := newClient(t, s.URL).Query(t.Context(), GraphQLQuery{
		Name:      "Viewer",
		Text:      `($n: Int) { viewer { login } } mutation Other { deleteRef }`,
		Variables: map[string]any{"n": 1},
	}, &out)
	if err != nil || out.Viewer.Login != "o" {
		t.Errorf("out = %+v, err = %v", out, err)
	}

	want := []sentQuery{{
		Query:         `query Viewer ($n: Int) { viewer { login } } mutation Other { deleteRef }`,
		OperationName: "Viewer",
		Variables:     map[string]any{"n": 1.0},
	}}
	if got := s.queries(t); s.received()[0].method != http.MethodPost || !reflect.DeepEqual(got, want) {
		t.Errorf("sent %s %+v, want %+v", s.received()[0].method, got, want)
	}
}

func TestQueryRefusesANameThatIsNotOne(t *testing.T) {
	s := newServer(t, answer(200, `{"data":{}}`))
	c := newClient(t, s.URL)

	for _, name := range []string{
		"", "1a", "a b", "a-b", "a\n", "\na", "é", "a{x} mutation b", "a#", "a\x00", "a(", "a,", "\ufeffa",
	} {
		if err := c.Query(t.Context(), GraphQLQuery{Name: name, Text: "{x}"}, &struct{}{}); err == nil {
			t.Errorf("the name %q was accepted", name)
		}
	}

	if got := len(s.received()); got != 0 {
		t.Errorf("server got %d requests", got)
	}

	for _, name := range []string{"_", "a1", "_A9_z"} {
		if err := c.Query(t.Context(), GraphQLQuery{Name: name, Text: "{x}"}, &struct{}{}); err != nil {
			t.Errorf("the name %q: %v", name, err)
		}
	}
}

func TestQueryFailsWhole(t *testing.T) {
	tests := map[string]struct {
		body string
		// errors are those of the *GraphQLError expected; text is empty when another error is.
		errors []GraphQLErrorEntry
		text   string
	}{
		"partial data": {
			`{"data":{"n":2},"errors":[{"type":"NOT_FOUND","path":["a",3,"b"],"message":"no b"},{"message":"bad"}]}`,
			[]GraphQLErrorEntry{{Type: "NOT_FOUND", Message: "no b", Path: []any{"a", 3, "b"}}, {Message: "bad"}},
			"github: query Q: NOT_FOUND no b; bad",
		},
		"a type beside a quoted rate limit": {
			`{"data":null,"errors":[{"type":"NOT_FOUND","message":"no repository 'rate limit'"}]}`,
			[]GraphQLErrorEntry{{Type: "NOT_FOUND", Message: "no repository 'rate limit'"}},
			"github: query Q: NOT_FOUND no repository 'rate limit'",
		},
		"an untyped entry quoting a rate limit": {
			`{"errors":[{"message":"Variable $state of type IssueState! was provided invalid value (Expected \"rate limit\" to be one of: OPEN, CLOSED)"}]}`,
			[]GraphQLErrorEntry{{Message: `Variable $state of type IssueState! was provided invalid value (Expected "rate limit" to be one of: OPEN, CLOSED)`}},
			`github: query Q: Variable $state of type IssueState! was provided invalid value (Expected "rate limit" to be one of: OPEN, CLOSED)`,
		},
		"an entry of another form": {
			`{"data":{"n":2},"errors":["text",{"type":7,"path":"a","message":"bad"}]}`,
			[]GraphQLErrorEntry{{}, {Message: "bad"}},
			"github: query Q: ; bad",
		},
		"null data":             {`{"data":null}`, nil, "github: query Q: the answer holds no data"},
		"no data":               {`{}`, nil, "github: query Q: the answer holds no data"},
		"errors that are a map": {`{"data":{"n":2},"errors":{"message":"bad"}}`, nil, ""},
		"a null answer":         {`null`, nil, ""},
		"an array":              {`[{"data":{"n":2}}]`, nil, ""},
		"no JSON":               {`<html>`, nil, ""},
		"an empty body":         {``, nil, ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, answer(200, tt.body))
			out := struct{ N int }{1}

			err := newClient(t, s.URL).Query(t.Context(), GraphQLQuery{Name: "Q", Text: "{n}"}, &out)
			if err == nil || out.N != 1 || len(s.received()) != 1 {
				t.Fatalf("out = %+v, err = %v after %d requests", out, err, len(s.received()))
			}

			var failed *GraphQLError
			if errors.As(err, &failed) != (tt.text != "") {
				t.Fatalf("err = %v", err)
			}

			if failed != nil && (failed.Operation != "Q" || !reflect.DeepEqual(failed.Errors, tt.errors) || err.Error() != tt.text) {
				t.Errorf("err = %v, with %#v", err, failed.Errors)
			}
		})
	}
}

func TestQueryWaitsOutARateLimit(t *testing.T) {
	const second = time.Second

	byType := `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"slow down"}]}`
	byMessage := `{"data":{"x":"` + strings.Repeat("x", 100<<10) + `"},"errors":[{"message":"You have exceeded a secondary Rate Limit"}]}`
	byQuota := `{"errors":[{"message":"API rate limit exceeded for user ID 1"}]}`
	ok := answer(200, `{"data":{"n":2}}`)
	reset := dated(testStart(), answer(200, byType, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1893553475"))

	tests := map[string]struct {
		answers []http.HandlerFunc
		sleeps  []time.Duration
		// message is that of the *RateLimitError expected, empty for a success.
		message string
	}{
		"by type": {[]http.HandlerFunc{answer(200, byType, "Retry-After", "7"), ok}, []time.Duration{7 * second}, ""},
		"by the other type": {
			[]http.HandlerFunc{answer(200, `{"errors":[{"type":"RATE_LIMIT"}]}`, "Retry-After", "7"), ok},
			[]time.Duration{7 * second}, "",
		},
		"by message":           {[]http.HandlerFunc{answer(200, byMessage), ok}, []time.Duration{time.Minute}, ""},
		"by the quota message": {[]http.HandlerFunc{answer(200, byQuota), ok}, []time.Duration{time.Minute}, ""},
		"until the reset":      {[]http.HandlerFunc{reset, ok}, []time.Duration{30 * second}, ""},
		"past the ceiling":     {[]http.HandlerFunc{answer(200, byType, "Retry-After", "61")}, nil, "slow down"},
		"doubled past it":      {[]http.HandlerFunc{answer(200, byMessage)}, []time.Duration{time.Minute}, "You have exceeded a secondary Rate Limit"},
		"after a 502":          {[]http.HandlerFunc{answer(502, ""), answer(200, byType), ok}, []time.Duration{second / 2, time.Minute}, ""},
		"last call of a quota": {[]http.HandlerFunc{answer(200, `{"data":{"n":2}}`, "X-RateLimit-Remaining", "0")}, nil, ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.answers...)
			clk := newSleepClock()
			out := struct{ N int }{1}

			err := newClient(t, s.URL, WithClock(clk)).Query(t.Context(), GraphQLQuery{Name: "Q", Text: "{n}"}, &out)

			var limit *RateLimitError

			switch {
			case tt.message == "":
				if err != nil || out.N != 2 {
					t.Errorf("out = %+v, err = %v", out, err)
				}
			case !errors.As(err, &limit) || out.N != 1:
				t.Errorf("out = %+v, err = %v", out, err)
			case !limit.Authenticated || limit.Status == nil || limit.Status.StatusCode != 200 || limit.Status.Message != tt.message:
				t.Errorf("limit = %+v, status = %+v", limit, limit.Status)
			}

			if got := clk.slept(); !slices.Equal(got, tt.sleeps) {
				t.Errorf("slept %v, want %v", got, tt.sleeps)
			}

			if got := len(s.received()); got != len(tt.sleeps)+1 {
				t.Errorf("server got %d requests, want %d", got, len(tt.sleeps)+1)
			}
		})
	}
}

func TestQueryKeepsTheResponseCap(t *testing.T) {
	s := newServer(t, answer(200, `{"errors":[{"type":"RATE_LIMITED"}]}`))

	err := newClient(t, s.URL, WithMaxResponseBytes(10)).Query(t.Context(), GraphQLQuery{Name: "Q", Text: "{n}"}, &struct{}{})

	var large *httpclient.ResponseTooLargeError
	if !errors.As(err, &large) || len(s.received()) != 1 {
		t.Errorf("err = %v after %d requests", err, len(s.received()))
	}
}

func TestARESTAnswerIsNotLookedAtForGraphQLErrors(t *testing.T) {
	const body = `{"errors":[{"type":"RATE_LIMITED","message":"rate limit"}]}`

	s := newServer(t, answer(200, body))

	resp, err := newClient(t, s.URL).Read(t.Context(), Request{Method: "GET", Path: "/x"})
	if err != nil || string(resp.Body) != body || len(s.received()) != 1 {
		t.Errorf("resp = %+v, err = %v after %d requests", resp, err, len(s.received()))
	}
}

func TestGraphQLURL(t *testing.T) {
	for apiURL, want := range map[string]string{
		"https://api.github.com": "https://api.github.com/graphql",
		"https://ghe/api/v3":     "https://ghe/api/graphql",
	} {
		if got := graphQLURL(apiURL); got != want {
			t.Errorf("graphQLURL(%q) = %q, want %q", apiURL, got, want)
		}
	}

	for path, want := range map[string]string{"": "/graphql", "/": "/graphql", "/api/v3": "/api/graphql", "/api/v3/": "/api/graphql"} {
		s := newServer(t, answer(200, `{"data":{}}`))

		if err := newClient(t, s.URL+path).Query(t.Context(), GraphQLQuery{Name: "Q", Text: "{n}"}, &struct{}{}); err != nil {
			t.Fatal(err)
		}

		if got := s.received()[0]; got.uri != want || got.header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("%q: sent to %s with %q, want %s", path, got.uri, got.header.Get("Authorization"), want)
		}
	}
}

// pageOf answers with one page, whose pageInfo is info.
func pageOf(info string) http.HandlerFunc { return answer(200, `{"data":{"pageInfo":`+info+`}}`) }

func readPageInfo(data json.RawMessage) (PageInfo, error) {
	var page struct{ PageInfo PageInfo }

	err := json.Unmarshal(data, &page)

	return page.PageInfo, err
}

func TestQueryPages(t *testing.T) {
	next := func(cursor string) http.HandlerFunc {
		return pageOf(`{"hasNextPage":true,"endCursor":"` + cursor + `"}`)
	}
	last := pageOf(`{"hasNextPage":false,"endCursor":null}`)

	tests := map[string]struct {
		maxPages int
		answers  []http.HandlerFunc
		// cursors are those of the requests, nil for a request without one.
		cursors []any
		// text is part of the error, empty for a success.
		text string
	}{
		"one page":                {0, []http.HandlerFunc{last}, []any{nil}, ""},
		"three pages":             {3, []http.HandlerFunc{next("a"), next("b"), last}, []any{nil, "a", "b"}, ""},
		"a null cursor":           {0, []http.HandlerFunc{pageOf(`{"hasNextPage":true,"endCursor":null}`)}, []any{nil}, "without a cursor"},
		"an empty cursor":         {0, []http.HandlerFunc{next("a"), next("")}, []any{nil, "a"}, "without a cursor"},
		"the cursor before again": {0, []http.HandlerFunc{next("a")}, []any{nil, "a"}, `"a" came twice`},
		"an earlier cursor again": {0, []http.HandlerFunc{next("a"), next("b"), next("a")}, []any{nil, "a", "b"}, `"a" came twice`},
		"the bound":               {2, []http.HandlerFunc{next("a"), next("b")}, []any{nil, "a"}, "github: list /graphql: more to read after 2 pages"},
		"a page with errors": {
			0,
			[]http.HandlerFunc{next("a"), answer(200, `{"data":{},"errors":[{"message":"bad"}]}`)},
			[]any{nil, "a"},
			"bad",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.answers...)
			variables := map[string]any{"owner": "o"}

			err := newClient(t, s.URL).QueryPages(t.Context(), GraphQLQuery{Name: "Q", Text: "{n}", Variables: variables}, tt.maxPages, readPageInfo)
			if (err == nil) != (tt.text == "") || err != nil && !strings.Contains(err.Error(), tt.text) {
				t.Errorf("err = %v, want %q", err, tt.text)
			}

			var bound *PageLimitError
			if errors.As(err, &bound) != (name == "the bound") || bound != nil && *bound != (PageLimitError{Path: "/graphql", MaxPages: 2}) {
				t.Errorf("err = %#v", err)
			}

			var want []map[string]any

			for _, cursor := range tt.cursors {
				sent := map[string]any{"owner": "o"}
				if cursor != nil {
					sent["cursor"] = cursor
				}

				want = append(want, sent)
			}

			var got []map[string]any
			for _, q := range s.queries(t) {
				got = append(got, q.Variables)
			}

			if !reflect.DeepEqual(got, want) {
				t.Errorf("sent the variables %v, want %v", got, want)
			}

			if !reflect.DeepEqual(variables, map[string]any{"owner": "o"}) {
				t.Errorf("the variables of the caller are %v", variables)
			}
		})
	}
}

func TestQueryPagesReadsFortyPagesByDefault(t *testing.T) {
	s := newServer(t, pageOf(`{}`))
	pages := 0

	err := newClient(t, s.URL).QueryPages(t.Context(), GraphQLQuery{Name: "Q", Text: "{n}"}, 0,
		func(json.RawMessage) (PageInfo, error) {
			pages++

			return PageInfo{HasNextPage: true, EndCursor: strings.Repeat("c", pages)}, nil
		})

	var bound *PageLimitError
	if !errors.As(err, &bound) || bound.MaxPages != 40 || pages != 40 {
		t.Errorf("err = %v after %d pages", err, pages)
	}
}

func TestQueryPagesReturnsTheErrorOfTheCallback(t *testing.T) {
	s := newServer(t, pageOf(`{}`))
	want := errors.New("stop")

	err := newClient(t, s.URL).QueryPages(t.Context(), GraphQLQuery{Name: "Q", Text: "{n}"}, 0,
		func(json.RawMessage) (PageInfo, error) { return PageInfo{HasNextPage: true, EndCursor: "a"}, want })
	if err != want || len(s.received()) != 1 {
		t.Errorf("err = %v after %d requests", err, len(s.received()))
	}
}

func TestQueryPagesRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		maxPages int
		query    GraphQLQuery
	}{
		"a negative bound":  {-1, GraphQLQuery{Name: "Q"}},
		"a cursor":          {0, GraphQLQuery{Name: "Q", Variables: map[string]any{"cursor": nil}}},
		"a name that is no": {0, GraphQLQuery{Name: "Q\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, pageOf(`{}`))

			if err := newClient(t, s.URL).QueryPages(t.Context(), tt.query, tt.maxPages, readPageInfo); err == nil || len(s.received()) != 0 {
				t.Errorf("err = %v after %d requests", err, len(s.received()))
			}
		})
	}
}
