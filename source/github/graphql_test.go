package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.vipengele.org/commons/logging"
)

func TestBothClientTypesQuery(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"n":2}}`)
	}))
	t.Cleanup(s.Close)

	opts := []Option{WithAPIURL(s.URL), WithLogger(logging.Discard())}

	reading, err := NewReadClient("tool", "", opts...)
	if err != nil {
		t.Fatal(err)
	}

	writing, err := NewClient("tool", Token(""), opts...)
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []interface {
		Query(ctx context.Context, query GraphQLQuery, out any) error
		QueryPages(ctx context.Context, query GraphQLQuery, maxPages int, page func(json.RawMessage) (PageInfo, error)) error
	}{reading, writing} {
		var out struct{ N int }

		query := GraphQLQuery{Name: "Q", Text: "{n}"}
		if err := c.Query(t.Context(), query, &out); err != nil || out.N != 2 {
			t.Errorf("%T: out = %+v, err = %v", c, out, err)
		}

		pages := 0

		err := c.QueryPages(t.Context(), query, 0, func(json.RawMessage) (PageInfo, error) {
			pages++

			return PageInfo{}, nil
		})
		if err != nil || pages != 1 {
			t.Errorf("%T: %d pages, err = %v", c, pages, err)
		}
	}
}
