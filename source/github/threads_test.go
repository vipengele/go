package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
)

type graphQLRequest struct {
	Query         string
	OperationName string
	Variables     map[string]any
}

// answeringQueries returns a client of a server that gives the data of answers in turn, the last one
// again after them, and a function that returns the requests the server got.
func answeringQueries(t *testing.T, answers ...string) (*ReadClient, func() []graphQLRequest) {
	t.Helper()

	var (
		mu       sync.Mutex
		requests []graphQLRequest
	)

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if r.Method != http.MethodPost || r.URL.RequestURI() != "/graphql" {
			t.Errorf("request = %s %s, want POST /graphql", r.Method, r.URL.RequestURI())
		}

		var request graphQLRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}

		_, _ = io.WriteString(w, `{"data":`+answers[min(len(requests), len(answers)-1)]+`}`)
		requests = append(requests, request)
	}))
	t.Cleanup(s.Close)

	c, err := NewReadClient("tool", "", WithAPIURL(s.URL), WithLogger(logging.Discard()))
	if err != nil {
		t.Fatal(err)
	}

	return c, func() []graphQLRequest {
		mu.Lock()
		defer mu.Unlock()

		return requests
	}
}

const lastPage = `{"hasNextPage": false, "endCursor": null}`

func nextPage(cursor string) string {
	return fmt.Sprintf(`{"hasNextPage": true, "endCursor": %q}`, cursor)
}

func threadsAnswer(pageInfo string, threads ...string) string {
	return `{"repository": {"pullRequest": {"reviewThreads": {"nodes": [` + strings.Join(threads, ",") +
		`], "pageInfo": ` + pageInfo + `}}}}`
}

func threadJSON(id, pageInfo string, comments ...int) string {
	return fmt.Sprintf(`{"id": %q, "path": "a.go", "isResolved": false, "isOutdated": false, "comments": %s}`,
		id, commentsJSON(pageInfo, comments...))
}

func commentsAnswer(pageInfo string, comments ...int) string {
	return `{"node": {"comments": ` + commentsJSON(pageInfo, comments...) + `}}`
}

func commentsJSON(pageInfo string, comments ...int) string {
	nodes := make([]string, 0, len(comments))
	for _, id := range comments {
		nodes = append(nodes, fmt.Sprintf(`{"fullDatabaseId": "%d", "author": null}`, id))
	}

	return `{"nodes": [` + strings.Join(nodes, ",") + `], "pageInfo": ` + pageInfo + `}`
}

// commentIDs returns the ids of the comments of each thread, under the id of the thread.
func commentIDs(threads []ReviewThread) string {
	var out strings.Builder

	for _, thread := range threads {
		fmt.Fprintf(&out, "%s:", thread.ID)

		for _, comment := range thread.Comments {
			fmt.Fprintf(&out, " %d", comment.ID)
		}

		out.WriteString("\n")
	}

	return out.String()
}

func TestReviewThreads(t *testing.T) {
	c, requests := answeringQueries(t, threadsAnswer(lastPage, `{
		"id": "T1", "path": "a.go", "isResolved": true, "isOutdated": true, "comments": {"nodes": [
			{"fullDatabaseId": "3000000000", "author": {"__typename": "User", "login": "octocat", "databaseId": 583231},
				"authorAssociation": "MEMBER", "body": "Why?",
				"url": "https://github.com/o/r/pull/7#discussion_r3000000000", "createdAt": "2026-01-02T03:04:05Z"},
			{"fullDatabaseId": "3000000001", "author": null, "authorAssociation": "NONE", "body": "Because",
				"url": "https://github.com/o/r/pull/7#discussion_r3000000001", "createdAt": "2026-01-03T03:04:05Z"}
		], "pageInfo": {"hasNextPage": false, "endCursor": "c1"}}}`))

	got, err := c.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []ReviewThread{{
		ID: "T1", Path: "a.go", Resolved: true, Outdated: true,
		Comments: []ReviewThreadComment{
			{
				ID: 3000000000, Author: Actor{ID: 583231, Login: "octocat", Type: "User"}, AuthorAssociation: "MEMBER", Body: "Why?",
				URL:       "https://github.com/o/r/pull/7#discussion_r3000000000",
				CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			},
			{
				ID: 3000000001, AuthorAssociation: "NONE", Body: "Because",
				URL:       "https://github.com/o/r/pull/7#discussion_r3000000001",
				CreatedAt: time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC),
			},
		},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReviewThreads() = %+v, want %+v", got, want)
	}

	wantVariables(t, requests(), []map[string]any{
		{"owner": "o", "repo": "r", "number": 7.0, "threads": 25.0, "comments": 3.0},
	})

	query := requests()[0].Query
	for _, part := range []string{
		"query ReviewThreads (", "reviewThreads(first: $threads, after: $cursor)", "comments(first: $comments)",
		"fullDatabaseId author { __typename login", "} authorAssociation body url createdAt",
		"... on User { databaseId }", "... on Bot { databaseId }",
		"... on Organization { databaseId }", "... on Mannequin { databaseId }",
	} {
		if !strings.Contains(query, part) {
			t.Errorf("the query holds no %q:\n%s", part, query)
		}
	}
}

func wantVariables(t *testing.T, requests []graphQLRequest, want []map[string]any) {
	t.Helper()

	got := make([]map[string]any, 0, len(requests))
	for _, request := range requests {
		got = append(got, request.Variables)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("variables = %v, want %v", got, want)
	}
}

func TestAPullRequestWithoutThreadsHasAnEmptyList(t *testing.T) {
	c, _ := answeringQueries(t, threadsAnswer(lastPage))

	if got, err := c.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{}); err != nil || got == nil || len(got) != 0 {
		t.Errorf("ReviewThreads() = %#v, %v", got, err)
	}
}

// The first and the last thread of a page are the ones whose comments take three pages, so that the
// reading of comments meets both boundaries of a page of threads.
func TestReviewThreadsReadsThePagesOfBothLevels(t *testing.T) {
	c, requests := answeringQueries(t,
		threadsAnswer(nextPage("t1"),
			threadJSON("A", nextPage(`a"1`), 1, 2), threadJSON("B", lastPage, 7), threadJSON("C", nextPage("c1"), 8, 9)),
		commentsAnswer(nextPage("a2"), 3, 4),
		commentsAnswer(lastPage, 5, 6),
		commentsAnswer(nextPage("c2"), 10, 11),
		commentsAnswer(lastPage, 12),
		threadsAnswer(nextPage("t2"), threadJSON("D", lastPage, 13)),
		threadsAnswer(lastPage, threadJSON("E", lastPage, 14)),
	)

	got, err := c.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{PageSize: 3, MaxPages: 3})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := commentIDs(got), "A: 1 2 3 4 5 6\nB: 7\nC: 8 9 10 11 12\nD: 13\nE: 14\n"; got != want {
		t.Errorf("comments =\n%s\nwant\n%s", got, want)
	}

	threads := func(cursor string) map[string]any {
		return map[string]any{
			"owner": "o", "repo": "r", "number": 7.0, "threads": 3.0, "comments": 3.0, "cursor": cursor,
		}
	}
	first := threads("")
	delete(first, "cursor")

	wantVariables(t, requests(), []map[string]any{
		first,
		{"thread": "A", "comments": 3.0},
		{"thread": "A", "comments": 3.0, "cursor": "a2"},
		{"thread": "C", "comments": 3.0},
		{"thread": "C", "comments": 3.0, "cursor": "c2"},
		threads("t1"),
		threads("t2"),
	})

	// The first request for the rest of a thread starts at the default of its cursor.
	for i, start := range map[int]string{1: `$cursor: String = "a\"1")`, 3: `$cursor: String = "c1")`} {
		query := requests()[i].Query
		if !strings.Contains(query, start) || !strings.Contains(query, "comments(first: $comments, after: $cursor)") {
			t.Errorf("request %d does not start at %s:\n%s", i, start, query)
		}
	}
}

// Comment bodies are large and anyone can write them, so the request for many threads asks for few
// comments of each, which keeps its answer under the cap on a response.
func TestReviewThreadsAsksForFewCommentsWithEachThreadByDefault(t *testing.T) {
	c, requests := answeringQueries(t,
		threadsAnswer(lastPage, threadJSON("A", nextPage("a1"), 1, 2, 3)),
		commentsAnswer(lastPage, 4),
	)

	got, err := c.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := commentIDs(got), "A: 1 2 3 4\n"; got != want {
		t.Errorf("comments = %q, want %q", got, want)
	}

	wantVariables(t, requests(), []map[string]any{
		{"owner": "o", "repo": "r", "number": 7.0, "threads": 25.0, "comments": 3.0},
		{"thread": "A", "comments": 50.0},
	})
}

func TestReviewThreadsFailsWhole(t *testing.T) {
	const noCursor = `{"hasNextPage": true, "endCursor": null}`

	long := threadsAnswer(lastPage, threadJSON("A", nextPage("a1"), 1))

	for name, answers := range map[string][]string{
		"no cursor to the next threads":           {threadsAnswer(noCursor, threadJSON("A", lastPage, 1))},
		"no cursor to the comments of a thread":   {threadsAnswer(lastPage, threadJSON("A", noCursor, 1))},
		"no cursor to further comments":           {long, commentsAnswer(noCursor, 2)},
		"a repeated cursor of threads":            {threadsAnswer(nextPage("t1"), threadJSON("A", lastPage, 1))},
		"a repeated cursor of comments":           {long, commentsAnswer(nextPage("a2"), 2)},
		"the cursor that came with the thread":    {long, commentsAnswer(nextPage("a1"), 2)},
		"a null repository":                       {`{"repository": null}`},
		"a null pull request":                     {`{"repository": {"pullRequest": null}}`},
		"a null thread":                           {threadsAnswer(lastPage, "null")},
		"threads without a pageInfo":              {threadsAnswer("null", threadJSON("A", lastPage, 1))},
		"a thread without comments":               {threadsAnswer(lastPage, `{"id": "A", "comments": null}`)},
		"comments without a pageInfo":             {threadsAnswer(lastPage, threadJSON("A", "null", 1))},
		"a null comment":                          {threadsAnswer(lastPage, `{"id": "A", "comments": {"nodes": [null], "pageInfo": `+lastPage+`}}`)},
		"a thread that is gone":                   {long, `{"node": null}`},
		"a node of another type":                  {long, `{"node": {}}`},
		"further comments without a pageInfo":     {long, commentsAnswer("null", 2)},
		"threads that are not an object":          {`{"repository": 1}`},
		"further comments that are not an object": {long, `{"node": 1}`},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := answeringQueries(t, answers...)

			got, err := c.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{})

			// A bound that ends an endless read would hide that the cursor went unchecked.
			var limit *PageLimitError
			if got != nil || err == nil || errors.As(err, &limit) {
				t.Errorf("ReviewThreads() = %+v, %v, want an error that is no *PageLimitError", got, err)
			}
		})
	}
}

func TestReviewThreadsPastThePageLimitAreAnError(t *testing.T) {
	for name, answers := range map[string][]string{
		"threads": {
			threadsAnswer(nextPage("t1"), threadJSON("A", lastPage, 1)),
			threadsAnswer(nextPage("t2"), threadJSON("B", lastPage, 2)),
		},
		"comments": {
			threadsAnswer(lastPage, threadJSON("A", nextPage("a1"), 1)),
			commentsAnswer(nextPage("a2"), 2),
			commentsAnswer(nextPage("a3"), 3),
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, requests := answeringQueries(t, answers...)

			got, err := c.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{MaxPages: 2})
			wantPageLimit(t, len(got), err)

			if len(requests()) != len(answers) {
				t.Errorf("server got %d requests, want %d", len(requests()), len(answers))
			}
		})
	}
}

func TestReviewThreadsRefusesOptions(t *testing.T) {
	for _, opts := range []ListOptions{{PageSize: -1}, {PageSize: 101}, {MaxPages: -1}} {
		c, requests := answeringQueries(t, threadsAnswer(lastPage))

		got, err := c.ReviewThreads(t.Context(), "o", "r", 7, opts)
		if got != nil || err == nil || len(requests()) != 0 {
			t.Errorf("%+v: ReviewThreads() = %v, %v after %d requests", opts, got, err, len(requests()))
		}
	}
}

func TestReviewThreadsAcceptsTheLargestPageSize(t *testing.T) {
	c, requests := answeringQueries(t, threadsAnswer(lastPage))

	if _, err := c.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{PageSize: 100}); err != nil {
		t.Fatal(err)
	}

	wantVariables(t, requests(), []map[string]any{
		{"owner": "o", "repo": "r", "number": 7.0, "threads": 100.0, "comments": 100.0},
	})
}

func TestABotIsTheSameActorInAThreadAndAReviewComment(t *testing.T) {
	overREST, _ := answering(t, `[{"id": 10, "user": {"id": 175, "login": "app[bot]", "type": "Bot"}}]`)

	comments, err := overREST.ReviewComments(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	overGraphQL, _ := answeringQueries(t, threadsAnswer(lastPage, `{"id": "A", "comments": {"nodes": [
		{"fullDatabaseId": "10", "author": {"__typename": "Bot", "login": "app", "databaseId": 175}}], "pageInfo": `+lastPage+`}}`))

	threads, err := overGraphQL.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	got, want := threads[0].Comments[0], comments[0]
	if got.ID != want.ID || got.Author != want.Author {
		t.Errorf("the thread gives %d by %+v, ReviewComments %d by %+v", got.ID, got.Author, want.ID, want.Author)
	}
}

func TestABotSpelledTwoWaysIsOneAccountByID(t *testing.T) {
	overREST, _ := answering(t, `[{"id": 10, "user": {"id": 175, "login": "Reviewer", "type": "Bot"}}]`)

	comments, err := overREST.ReviewComments(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	overGraphQL, _ := answeringQueries(t, threadsAnswer(lastPage, `{"id": "A", "comments": {"nodes": [
		{"fullDatabaseId": "10", "author": {"__typename": "Bot", "login": "reviewer-app", "databaseId": 175}}],
		"pageInfo": `+lastPage+`}}`))

	threads, err := overGraphQL.ReviewThreads(t.Context(), "o", "r", 7, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	got, want := threads[0].Comments[0].Author, comments[0].Author
	if got.Login == want.Login {
		t.Fatalf("both reads spell the login %q, so the test compares nothing", got.Login)
	}

	if got.ID != 175 || want.ID != 175 {
		t.Errorf("the thread gives the id %d, ReviewComments %d, want 175", got.ID, want.ID)
	}
}
